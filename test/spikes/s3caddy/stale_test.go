//go:build spike

package s3caddy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// serve starts Caddy with one upstream and returns a client for its admin API.
func serve(t *testing.T, cfg func(dir string) []byte) (dir string, admin *http.Client) {
	t.Helper()
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("CADDY_BIN not set")
	}
	dir, err := os.MkdirTemp("", "s3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	initial := filepath.Join(dir, "initial.json")
	if err := os.WriteFile(initial, cfg(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	startCaddy(t, bin, dir, "run", "--config", initial)
	waitFor(t, 20*time.Second, func() error {
		_, _, err := request(siteClient(false), http.MethodGet, "0s", nil)
		return err
	})
	return dir, unixClient(filepath.Join(dir, "admin.sock"))
}

// clientOn does the TLS handshake on an already open TCP connection and returns
// a client that can use only that connection.
func clientOn(t *testing.T, raw net.Conn, alpn string) *http.Client {
	t.Helper()
	conn := tls.Client(raw, &tls.Config{ServerName: siteHost, InsecureSkipVerify: true, NextProtos: []string{alpn}})
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake after reload: %v", err)
	}
	var used atomic.Bool
	tr := &http.Transport{DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
		if used.Swap(true) {
			return nil, errors.New("server closed the connection")
		}
		return conn, nil
	}}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(alpn == "http/1.1")
	tr.Protocols.SetHTTP2(alpn == "h2")
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// A connection that always has a request in flight is never idle, so nothing
// closes it: it keeps the configuration that was current when it was accepted.
func TestBusyConnectionKeepsOldConfiguration(t *testing.T) {
	for _, grace := range []string{"", "3s"} {
		t.Run("grace_period="+strconv.Quote(grace), func(t *testing.T) {
			t.Setenv("S3_GRACE", grace)
			v1, v2 := startBackend(t, "v1"), startBackend(t, "v2")
			dir, admin := serve(t, func(dir string) []byte { return config(t, dir, v1.addr, true) })

			raw, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(httpsPort))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			time.Sleep(500 * time.Millisecond)
			if status, body, err := load(admin, "127.0.0.1", config(t, dir, v2.addr, true)); err != nil || status != http.StatusOK {
				t.Fatalf("reload: %d %s %v", status, body, err)
			}
			reloaded := time.Now()
			time.Sleep(time.Second)
			client := clientOn(t, raw, "h2")

			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			defer wg.Wait()
			defer cancel()
			for range 2 { // overlapping slow requests keep the connection busy
				wg.Add(1)
				go func() {
					defer wg.Done()
					for ctx.Err() == nil {
						if _, _, err := request(client, http.MethodGet, "2s", nil); err != nil {
							return
						}
					}
				}()
				time.Sleep(time.Second)
			}

			last := ""
			for range 6 {
				version, _, err := request(client, http.MethodGet, "0s", nil)
				t.Logf("same connection, %2.0fs after the reload: %q %v", time.Since(reloaded).Seconds(), version, errText(err))
				last = version
				time.Sleep(2 * time.Second)
			}
			fresh, _, err := request(siteClient(true), http.MethodGet, "0s", nil)
			t.Logf("new connection at the same time: %q %v", fresh, errText(err))
			if last != "v2" {
				t.Errorf("busy connection still on the old configuration %.0fs after the reload", time.Since(reloaded).Seconds())
			}
		})
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// forwarder stands in for a stable upstream name whose target moves: new
// connections go to the current target, open ones stay where they are.
type forwarder struct {
	addr   string
	target atomic.Value // string
}

func startForwarder(t *testing.T, target string) *forwarder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &forwarder{addr: ln.Addr().String()}
	f.target.Store(target)
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", f.target.Load().(string))
			if err != nil {
				_ = in.Close()
				continue
			}
			pipe := func(dst, src net.Conn) {
				_, _ = io.Copy(dst, src)
				_ = dst.Close()
				_ = src.Close()
			}
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return f
}

// withKeepAlive sets whether Caddy reuses connections to the upstream.
func withKeepAlive(t *testing.T, cfg []byte, enabled bool) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(cfg, &doc); err != nil {
		t.Fatal(err)
	}
	server := doc["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["apps"].(map[string]any)
	proxy := server["routes"].([]any)[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	proxy["transport"] = map[string]any{"protocol": "http", "keep_alive": map[string]any{"enabled": enabled}}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Switching behind a stable upstream needs no reload at all.
func TestStableUpstreamSwitch(t *testing.T) {
	for _, keepAlive := range []bool{true, false} {
		t.Run("upstream_keepalive="+strconv.FormatBool(keepAlive), func(t *testing.T) {
			v1, v2 := startBackend(t, "v1"), startBackend(t, "v2")
			f := startForwarder(t, v1.addr)
			serve(t, func(dir string) []byte { return withKeepAlive(t, config(t, dir, f.addr, true), keepAlive) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := &tally{ok: map[string]int{}, staleConns: map[string]bool{}, badConns: map[string]bool{}}
			wg := runLoad(ctx, result)
			time.Sleep(3 * time.Second)
			f.target.Store(v2.addr)
			time.Sleep(time.Second)
			// Graceful stop, as a container receives SIGTERM.
			stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if err := v1.srv.Shutdown(stopCtx); err != nil {
				t.Fatalf("stop v1: %v", err)
			}
			time.Sleep(3 * time.Second)
			cancel()
			wg.Wait()

			total, fromNew := 0, 0
			for k, n := range result.ok {
				total += n
				if k[len(k)-2:] == "v2" {
					fromNew += n
				}
			}
			t.Logf("keep-alive=%t: ok=%d (new backend %d) failed=%d", keepAlive, total, fromNew, len(result.failures))
			for i, failure := range result.failures {
				if i == 4 {
					break
				}
				t.Logf("failure: %s", failure)
			}
		})
	}
}
