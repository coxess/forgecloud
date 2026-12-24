//go:build spike

package s3caddy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fileUpstreamConfig routes to whatever address the file at path holds at the
// time of the request. Unreachable or missing upstreams answer 503.
func fileUpstreamConfig(t *testing.T, dir, path string, keepAlive bool) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(withKeepAlive(t, config(t, dir, "{file."+path+"}", true), keepAlive), &doc); err != nil {
		t.Fatal(err)
	}
	server := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["apps"].(map[string]any)
	server["errors"] = map[string]any{"routes": []any{map[string]any{
		"handle": []any{map[string]any{"handler": "static_response", "status_code": 503}},
	}}}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// point replaces the upstream file atomically, as the agent would.
func point(t *testing.T, path, address string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T) int {
	t.Helper()
	res, err := siteClient(true).Get(fmt.Sprintf("https://%s:%d/", siteHost, httpsPort))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// Deployments switch by rewriting one file. Addresses alternate, so that a new
// backend reuses the address of one stopped earlier, as a container may.
func TestFileUpstreamSwitch(t *testing.T) {
	for _, keepAlive := range []bool{true, false} {
		t.Run("upstream_keepalive="+strconv.FormatBool(keepAlive), func(t *testing.T) {
			address := func(i int) string { return fmt.Sprintf("127.0.0.%d:%d", 2+i%2, sharedPort) }
			upstream := filepath.Join(t.TempDir(), "upstream")
			current := startBackendOn(t, "v0", address(0))
			point(t, upstream, current.addr)
			dir, _ := serve(t, func(dir string) []byte { return fileUpstreamConfig(t, dir, upstream, keepAlive) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := &tally{ok: map[string]int{}, staleConns: map[string]bool{}, badConns: map[string]bool{}}
			wg := runLoad(ctx, result)
			time.Sleep(3 * time.Second)

			const switches = 8
			var lastOld time.Duration // how long after a switch the old backend still answered
			for i := 1; i <= switches; i++ {
				next := startBackendOn(t, fmt.Sprintf("v%d", i), address(i))
				switched := time.Now()
				point(t, upstream, next.addr)
				// The old backend is still up, so a pooled connection to it would show here.
				for _, h2 := range []bool{false, true} {
					if got, _, err := request(siteClient(h2), http.MethodGet, "0s", nil); err != nil || got != next.version {
						t.Errorf("first request after switch %d, h2=%t: served by %q, error %v", i, h2, got, err)
					}
				}
				time.Sleep(time.Second)
				stopCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
				err := current.srv.Shutdown(stopCtx) // returns once requests in progress end
				stop()
				if err != nil {
					t.Fatalf("stop %s: %v", current.version, err)
				}
				lastOld = max(lastOld, time.Since(switched))
				current = next
				time.Sleep(time.Second)
			}
			cancel()
			wg.Wait()

			served, total := map[string]int{}, 0
			for k, n := range result.ok {
				served[k[strings.LastIndexByte(k, ' ')+1:]] += n
				total += n
			}
			t.Logf("keep-alive=%t switches=%d ok=%d failed=%d longest drain=%s served=%v",
				keepAlive, switches, total, len(result.failures), lastOld.Round(time.Millisecond), served)
			for i, failure := range result.failures {
				if i == 10 {
					break
				}
				t.Logf("failure: %s", failure)
			}
			if len(served) != switches+1 {
				t.Errorf("only %d of %d backends served requests", len(served), switches+1)
			}
			if len(result.failures) > 0 {
				logCaddyErrors(t, filepath.Join(dir, "caddy.log"))
				t.Errorf("%d requests failed", len(result.failures))
			}

			// No running container: the file is missing, empty or names a
			// backend that no longer exists.
			if err := current.srv.Close(); err != nil {
				t.Fatal(err)
			}
			t.Logf("stopped backend: %d", status(t))
			point(t, upstream, "fc-gone.invalid:3000")
			t.Logf("unknown name: %d", status(t))
			point(t, upstream, "")
			t.Logf("empty file: %d", status(t))
			if err := os.Remove(upstream); err != nil {
				t.Fatal(err)
			}
			if got := status(t); got != http.StatusServiceUnavailable {
				t.Errorf("missing file: status %d, want 503", got)
			} else {
				t.Logf("missing file: %d", got)
			}
		})
	}
}
