//go:build spike

// Package s3caddy is spike S-3: does a Caddy reload keep in-flight requests
// during an upstream switch? Run with a Caddy binary:
//
//	CADDY_BIN=/path/to/caddy go test -tags spike -v -count=1 ./test/spikes/s3caddy/
package s3caddy

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	siteHost  = "app.localhost"
	httpPort  = 18080
	httpsPort = 18443
)

type backend struct {
	version string
	addr    string
	srv     *http.Server
}

func startBackend(t *testing.T, version string) *backend {
	t.Helper()
	return startBackendOn(t, version, "127.0.0.1:0")
}

func startBackendOn(t *testing.T, version, address string) *backend {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if d, err := time.ParseDuration(r.URL.Query().Get("delay")); err == nil {
			time.Sleep(d)
		}
		_, _ = io.WriteString(w, version)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &backend{version: version, addr: ln.Addr().String(), srv: srv}
}

// config renders what the agent would load: the whole configuration every time.
func config(t *testing.T, dir, upstream string, withAdmin bool) []byte {
	t.Helper()
	cfg := map[string]any{
		"storage": map[string]any{"module": "file_system", "root": filepath.Join(dir, "data")},
		"apps": map[string]any{
			"pki": map[string]any{"certificate_authorities": map[string]any{
				"local": map[string]any{"install_trust": false},
			}},
			"http": map[string]any{
				"grace_period": os.Getenv("S3_GRACE"), // empty means wait for ever
				"http_port":    httpPort, "https_port": httpsPort,
				"servers": map[string]any{"apps": map[string]any{
					"listen": []string{fmt.Sprintf("127.0.0.1:%d", httpsPort)},
					"routes": []any{map[string]any{
						"match": []any{map[string]any{"host": []string{siteHost}}},
						"handle": []any{map[string]any{
							"handler":   "reverse_proxy",
							"upstreams": []any{map[string]any{"dial": upstream}},
						}},
					}},
				}},
			},
		},
	}
	if os.Getenv("S3_GRACE") == "" {
		delete(cfg["apps"].(map[string]any)["http"].(map[string]any), "grace_period")
	}
	if withAdmin {
		cfg["admin"] = map[string]any{"listen": "unix/" + filepath.Join(dir, "admin.sock")}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func unixClient(socket string) *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
}

// load posts a configuration. The Host header matters on a Unix socket.
func load(c *http.Client, host string, cfg []byte) (int, string, error) {
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/load", bytes.NewReader(cfg))
	if err != nil {
		return 0, "", err
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, string(body), err
}

func startCaddy(t *testing.T, bin, dir string, args ...string) *exec.Cmd {
	t.Helper()
	logFile, err := os.OpenFile(filepath.Join(dir, "caddy.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(os.Environ(), "HOME="+dir,
		"XDG_DATA_HOME="+filepath.Join(dir, "xdg-data"), "XDG_CONFIG_HOME="+filepath.Join(dir, "xdg-config"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logFile.Close()
	})
	return cmd
}

func siteClient(forceHTTP2 bool) *http.Client {
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{ServerName: siteHost, InsecureSkipVerify: true}, // local test CA
		MaxIdleConnsPerHost: 64,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, fmt.Sprintf("127.0.0.1:%d", httpsPort))
		},
	}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(!forceHTTP2)
	tr.Protocols.SetHTTP2(forceHTTP2)
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

// attempt describes how one request travelled, to tell a request cut while in
// flight apart from one written onto a connection that was just closed.
type attempt struct {
	reused  bool
	elapsed time.Duration
	conn    string // client side address, identifies the connection
}

func request(c *http.Client, method, delay string, info *attempt) (string, string, error) {
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader("payload")
	}
	req, err := http.NewRequest(method, fmt.Sprintf("https://%s:%d/?delay=%s", siteHost, httpsPort, delay), body)
	if err != nil {
		return "", "", err
	}
	if info != nil {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(g httptrace.GotConnInfo) {
				info.reused, info.conn = g.Reused, g.Conn.LocalAddr().String()
			},
		}))
		start := time.Now()
		defer func() { info.elapsed = time.Since(start) }()
	}
	res, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		return "", res.Proto, err
	}
	if res.StatusCode != http.StatusOK {
		return "", res.Proto, fmt.Errorf("status %d", res.StatusCode)
	}
	return string(got), res.Proto, nil
}

func parse(d string) time.Duration {
	v, _ := time.ParseDuration(d)
	return v
}

type tally struct {
	mu       sync.Mutex
	ok       map[string]int // "proto method version"
	slow     int
	failures []string

	// Set after the last switch to v2. Anything v1 serves later, or any 502,
	// comes from a connection still bound to an older configuration.
	switched             time.Time
	stale, bad           int
	staleConns, badConns map[string]bool
}

func (t *tally) observe(version, conn string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.switched.IsZero() || time.Since(t.switched) < time.Second {
		return
	}
	switch {
	case err == nil && version == "v1":
		t.stale++
		t.staleConns[conn] = true
	case err != nil && strings.Contains(err.Error(), "status 502"):
		t.bad++
		t.badConns[conn] = true
	}
}

func (t *tally) add(key string, slow bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.failures = append(t.failures, key+": "+err.Error())
		return
	}
	t.ok[key]++
	if slow {
		t.slow++
	}
}

// runLoad keeps 24 request loops per protocol busy until ctx ends. Every
// fourth loop sends requests that last 2 s, so some are always in flight.
func runLoad(ctx context.Context, result *tally) *sync.WaitGroup {
	var wg sync.WaitGroup
	for _, h2 := range []bool{false, true} {
		client := siteClient(h2)
		for i := range 24 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slow := i%4 == 0
				delay := "10ms"
				if slow {
					delay = "2s"
				}
				for n := 0; ctx.Err() == nil; n++ {
					method := http.MethodGet
					if n%2 == 1 {
						method = http.MethodPost
					}
					var info attempt
					version, _, err := request(client, method, delay, &info)
					name := "http/1.1"
					if h2 {
						name = "http/2"
					}
					if err != nil {
						// The deferred timing has run by now.
						err = fmt.Errorf("reused=%t cut_before_delay=%t after=%s: %w", info.reused,
							info.elapsed < parse(delay), info.elapsed.Round(time.Millisecond), err)
					}
					result.observe(version, info.conn, err)
					result.add(strings.TrimSpace(name+" "+method+" "+version), slow, err)
					time.Sleep(5 * time.Millisecond)
				}
			}()
		}
	}
	return &wg
}

func TestReloadKeepsInFlightRequests(t *testing.T) {
	bin := os.Getenv("CADDY_BIN")
	if bin == "" {
		t.Skip("CADDY_BIN not set")
	}
	dir, err := os.MkdirTemp("", "s3") // short path, Unix socket names are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "admin.sock")
	v1, v2 := startBackend(t, "v1"), startBackend(t, "v2")

	initial := filepath.Join(dir, "initial.json")
	if err := os.WriteFile(initial, config(t, dir, v1.addr, true), 0o600); err != nil {
		t.Fatal(err)
	}
	caddy := startCaddy(t, bin, dir, "run", "--config", initial)
	probe := siteClient(false)
	waitFor(t, 20*time.Second, func() error {
		_, _, err := request(probe, http.MethodGet, "0s", nil)
		return err
	})
	admin := unixClient(socket)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := &tally{ok: map[string]int{}, staleConns: map[string]bool{}, badConns: map[string]bool{}}
	wg := runLoad(ctx, result)

	// Baseline: the same load with no reload must not fail at all.
	time.Sleep(6 * time.Second)
	result.mu.Lock()
	baseline := len(result.failures)
	result.mu.Unlock()
	t.Logf("baseline without reload: failures=%d", baseline)

	// Phase 1: switch back and forth under load.
	upstreams := []*backend{v2, v1}
	const reloads = 12
	var slowest time.Duration
	for i := range reloads {
		time.Sleep(1500 * time.Millisecond)
		start := time.Now()
		status, body, err := load(admin, "127.0.0.1", config(t, dir, upstreams[i%2].addr, true))
		if err != nil || status != http.StatusOK {
			t.Fatalf("reload %d: status %d, body %s, err %v", i, status, body, err)
		}
		slowest = max(slowest, time.Since(start))
	}

	// Phase 2: the deployment sequence. Switch to v2, drain, stop v1.
	if status, body, err := load(admin, "127.0.0.1", config(t, dir, v2.addr, true)); err != nil || status != http.StatusOK {
		t.Fatalf("final switch: %d %s %v", status, body, err)
	}
	result.mu.Lock()
	result.switched = time.Now()
	result.mu.Unlock()
	time.Sleep(3 * time.Second) // longer than the slowest request
	stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := v1.srv.Shutdown(stopCtx); err != nil {
		t.Fatalf("stop v1: %v", err)
	}
	time.Sleep(2 * time.Second)

	// Phase 3: a configuration Caddy rejects must leave the last one serving.
	bad := bytes.Replace(config(t, dir, v2.addr, true), []byte(`"reverse_proxy"`), []byte(`"no_such_handler"`), 1)
	status, body, err := load(admin, "127.0.0.1", bad)
	t.Logf("rejected config: status=%d err=%v body=%.160s", status, err, body)
	if status != http.StatusBadRequest {
		t.Errorf("bad config: status %d, want 400", status)
	}
	time.Sleep(time.Second)

	cancel()
	wg.Wait()
	t.Logf("grace_period=%q: 1s after the last switch, old upstream served %d requests on %d connections, 502s=%d on %d connections",
		os.Getenv("S3_GRACE"), result.stale, len(result.staleConns), result.bad, len(result.badConns))

	total := 0
	for k, n := range result.ok {
		total += n
		t.Logf("%-28s %6d", k, n)
	}
	t.Logf("requests ok=%d (slow 2s=%d) failed=%d reloads=%d slowest reload=%s",
		total, result.slow, len(result.failures), reloads+1, slowest.Round(time.Millisecond))
	kinds := map[string]int{}
	for _, f := range result.failures {
		// Group by client, method, connection state and error, not by timing.
		head, tail, _ := strings.Cut(f, " after=")
		_, reason, _ := strings.Cut(tail, ": ")
		if _, rest, found := strings.Cut(reason, `": `); found {
			reason = rest // drop the URL
		}
		// Addresses differ per connection.
		if _, rest, found := strings.Cut(reason, fmt.Sprintf(":%d: ", httpsPort)); found {
			reason = rest
		}
		kinds[head+" | "+reason]++
	}
	for k, n := range kinds {
		t.Logf("failure kind: %-60s %d", k, n)
	}
	for i, f := range result.failures {
		// Every cut slow request matters, plus a sample of the rest.
		if i < 8 || strings.Contains(f, "delay=2s") {
			t.Logf("failure: %s", f)
		}
	}
	if len(result.failures) > 0 {
		logCaddyErrors(t, filepath.Join(dir, "caddy.log"))
		t.Errorf("%d requests failed", len(result.failures))
	}
	if got, _, err := request(probe, http.MethodGet, "0s", nil); err != nil || got != "v2" {
		t.Errorf("after switch: got %q, %v", got, err)
	}

	// Admin API behaviour the agent depends on.
	for _, host := range []string{"127.0.0.1", "", "localhost"} {
		status, body, err := load(admin, host, config(t, dir, v2.addr, true))
		t.Logf("admin Host %q: status=%d err=%v body=%.100s", host, status, err, strings.TrimSpace(body))
	}

	// A restart with --resume must serve the last configuration on its own.
	_ = caddy.Process.Kill()
	_ = caddy.Wait()
	_ = os.Remove(socket)
	startCaddy(t, bin, dir, "run", "--resume")
	waitFor(t, 20*time.Second, func() error {
		got, _, err := request(siteClient(false), http.MethodGet, "0s", nil)
		if err == nil && got != "v2" {
			err = errors.New("unexpected backend " + got)
		}
		return err
	})
	t.Log("--resume without --config restored the last route")

	// Omitting "admin" from a payload moves the admin API back to TCP.
	if c, err := net.DialTimeout("tcp", "127.0.0.1:2019", time.Second); err == nil {
		_ = c.Close()
		t.Skip("port 2019 already in use, cannot test the admin default")
	}
	status, body, err = load(unixClient(socket), "127.0.0.1", config(t, dir, v2.addr, false))
	t.Logf("load without admin block: status=%d err=%v body=%.100s", status, err, strings.TrimSpace(body))
	waitFor(t, 10*time.Second, func() error {
		c, err := net.DialTimeout("tcp", "127.0.0.1:2019", time.Second)
		if err != nil {
			return err
		}
		return c.Close()
	})
	t.Log("admin API is now listening on 127.0.0.1:2019, as warned in the routing design")
}

// logCaddyErrors prints the distinct request errors Caddy recorded.
func logCaddyErrors(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Logf("caddy log: %v", err)
		return
	}
	seen := map[string]int{}
	for _, line := range strings.Split(string(data), "\n") {
		var entry struct {
			Level, Logger, Msg, Error string
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Level != "error" {
			continue
		}
		seen[entry.Logger+" | "+entry.Msg]++
	}
	for k, n := range seen {
		t.Logf("caddy error: %-6d %.220s", n, k)
	}
}

func waitFor(t *testing.T, limit time.Duration, check func() error) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition not met in %s: %v", limit, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
