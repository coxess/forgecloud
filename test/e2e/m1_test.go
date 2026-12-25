//go:build e2e

// Package e2e runs milestone M1 over HTTP against the real server, the real
// installer and agent, PostgreSQL and Docker. It changes the host: /etc/hosts,
// the trust store and a systemd service. Run it only on a disposable machine,
// as .github/workflows/e2e.yml does.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	forgeHost = "forge.m1.internal"
	// Caddy issues certificates for .internal names from its own local CA, so
	// no public certificate authority is involved.
	appHost = "app.m1.internal"
	public  = "https://" + forgeHost + ":8443"
	// The registered address of the server. The test DNS answers it for the
	// application. The visitor dials this machine instead, and the name is kept out
	// of /etc/hosts, which the server's resolver would prefer to its DNS servers.
	serverIP  = "203.0.113.10"
	dnsAddr   = "127.0.0.1:5353"
	caddyRoot = "/var/lib/forgecloud-agent/caddy/data/caddy/pki/authorities/local/root.crt"
	trustDir  = "/usr/local/share/ca-certificates"
)

type object = map[string]any

func TestMilestone1(t *testing.T) {
	bin, database, repo, branch := need(t, "E2E_BIN"), need(t, "E2E_DATABASE_URL"), need(t, "E2E_GIT_URL"), need(t, "E2E_GIT_BRANCH")
	if os.Geteuid() != 0 {
		t.Fatal("run as root")
	}
	work := t.TempDir()

	run(t, nil, "sh", "-c", fmt.Sprintf("echo '127.0.0.1 %s' >>/etc/hosts", forgeHost))
	serveDNS(t)
	roots := serveProxy(t)

	// Control Plane.
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	env := []string{
		"FORGECLOUD_PUBLIC_URL=" + public,
		"FORGECLOUD_DATABASE_URL_FILE=" + write(t, work, "database-url", database),
		"FORGECLOUD_MASTER_KEY_FILE=" + write(t, work, "master-key", "1:"+base64.StdEncoding.EncodeToString(key)),
		"FORGECLOUD_CA_DIR=" + filepath.Join(work, "ca"),
		"FORGECLOUD_AGENT_ADDR=127.0.0.1:7443",
		"FORGECLOUD_INSTALL_DIR=" + bin,
		"FORGECLOUD_DNS_RESOLVERS=" + dnsAddr,
	}
	server := filepath.Join(bin, "forgecloud-server")
	run(t, env, server, "migrate")
	run(t, env, server, "admin", "create-ca")
	token := lastLine(output(t, env, server, "admin", "create-bootstrap-token"))
	kill := serve(t, env, server)

	c := &client{t: t, http: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}}
	ready := func() {
		t.Helper()
		eventually(t, time.Minute, "the Control Plane is ready", func() (bool, any) {
			res, err := c.http.Get(public + "/readyz")
			if err != nil {
				return false, err
			}
			_ = res.Body.Close()
			return res.StatusCode == http.StatusOK, res.Status
		})
	}
	ready()

	// Step 1: the user logs in.
	const email, password = "admin@example.com", "a long end to end passphrase"
	c.call("POST", "/auth/bootstrap", object{"token": token, "email": email, "display_name": "Admin", "password": password}, 201)
	c.cookie = ""
	c.call("POST", "/auth/login", object{"email": email, "password": password}, 200)
	c.call("GET", "/auth/me", nil, 200)

	// Step 2: the user registers a server.
	created := c.call("POST", "/servers", object{"name": "e2e-1", "public_ipv4": serverIP}, 201)
	serverID := str(created, "server", "id")
	if s := str(created, "server", "status"); s != "pending" {
		t.Fatalf("new server is %q", s)
	}
	command := str(created, "enrollment", "command")
	flags := regexp.MustCompile(`--server (\S+) --ca-pin (\S+)`).FindStringSubmatch(command)
	if flags == nil {
		t.Fatalf("install command %q", command)
	}

	// Step 3: the installer installs the agent, which connects.
	installer := filepath.Join(work, "agent.sh")
	run(t, nil, "curl", "-fsSL", public+"/install/agent.sh", "-o", installer)
	run(t, nil, "sh", installer, "--server", flags[1], "--ca-pin", flags[2],
		"--token-file", write(t, work, "enrolment-token", str(created, "enrollment", "token")),
		"--download-url", public+"/install")
	eventually(t, time.Minute, "the server is online with metrics", func() (bool, any) {
		s := c.call("GET", "/servers/"+serverID, nil, 200)
		return s["status"] == "online" && s["metrics"] != nil, s
	})

	// Step 4: the user connects a Git repository.
	project := str(c.call("POST", "/projects", object{"name": "E2E", "slug": "e2e"}, 201), "id")
	c.call("PUT", "/projects/"+project+"/servers/"+serverID, nil, 204)
	app := str(c.call("POST", "/projects/"+project+"/applications", object{
		"name": "Web", "slug": "web", "server_id": serverID, "git_url": repo, "git_branch": branch,
		"context_dir": "test/e2e/fixtures/app", "container_port": 8080, "health_path": "/", "health_timeout_seconds": 30,
	}, 201), "id")

	// Steps 5 to 7: deploy, watch the build live, pass the health check.
	queued := c.call("POST", "/applications/"+app+"/deployments", object{"type": "build"}, 202)
	first := str(queued, "id")
	if s := str(queued, "status"); s != "queued" {
		t.Fatalf("new deployment is %q", s)
	}
	live := c.follow(roots, first)
	done := c.finished(first, "succeeded")
	if sha := str(done, "commit_sha"); len(sha) != 40 && len(sha) != 64 {
		t.Fatalf("commit %q", sha)
	}
	select {
	case got := <-live:
		if !got.beforeEnd || !strings.Contains(got.text, "e2e-build-marker") {
			t.Errorf("live log: lines before the end %t, content:\n%s", got.beforeEnd, got.text)
		}
	case <-time.After(30 * time.Second):
		t.Error("the live log did not end")
	}
	c.running(app, first)

	// Step 8: the application is reachable on its domain over valid HTTPS.
	c.call("POST", "/applications/"+app+"/domains", object{"hostname": appHost}, 201)
	domain := func() object {
		return c.call("GET", "/applications/"+app+"/domains", nil, 200)["items"].([]any)[0].(object)
	}
	eventually(t, 2*time.Minute, "the DNS check passes", func() (bool, any) {
		d := domain()
		return d["status"] == "provisioning" || d["status"] == "active", d
	})
	var root []byte
	eventually(t, time.Minute, "Caddy creates its local CA", func() (bool, any) {
		var err error
		root, err = os.ReadFile(caddyRoot)
		return err == nil, err
	})
	// The agent judges the certificate with the system trust store, which it
	// reads once, so it has to restart after the local CA is added.
	trust(t, "forgecloud-e2e-caddy.crt", root)
	run(t, nil, "systemctl", "restart", "forgecloud-agent")
	eventually(t, 3*time.Minute, "the domain is active", func() (bool, any) {
		d := domain()
		return d["status"] == "active", d
	})
	appRoots := x509.NewCertPool()
	appRoots.AppendCertsFromPEM(root)
	visitor := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: appRoots}, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:443")
		},
	}}
	page := func() (int, string, error) {
		res, err := visitor.Get("https://" + appHost + "/")
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res.StatusCode, strings.TrimSpace(string(body)), err
	}
	serving := func() {
		t.Helper()
		eventually(t, time.Minute, "version 1 is served", func() (bool, any) {
			code, body, err := page()
			return code == 200 && body == "hello from version 1", fmt.Sprint(code, body, err)
		})
	}
	serving()

	// Step 9: logs and status are still correct after a reload, which for the
	// API is a new session reading them again.
	c.cookie = ""
	c.call("POST", "/auth/login", object{"email": email, "password": password}, 200)
	logs := c.logs(first)
	for _, want := range []string{"e2e-build-marker", "traffic switched to the new version"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log lacks %q:\n%s", want, logs)
		}
	}
	c.running(app, first)

	// M1 also: a broken deployment leaves the first version serving. Every
	// request during it must succeed.
	for _, broken := range []struct{ dockerfile, log string }{
		{"Dockerfile.unhealthy", "this version never listens"},
		{"Dockerfile.broken", "e2e-broken-build"},
	} {
		c.call("PATCH", "/applications/"+app, object{"dockerfile_path": broken.dockerfile}, 200)
		id := str(c.call("POST", "/applications/"+app+"/deployments", object{"type": "build"}, 202), "id")
		stop, result := make(chan struct{}), make(chan []string, 1)
		go func() {
			var bad []string
			for {
				if code, body, err := page(); code != 200 || body != "hello from version 1" {
					bad = append(bad, fmt.Sprint(code, " ", body, " ", err))
				}
				select {
				case <-stop:
					result <- bad
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
		}()
		failed := c.finished(id, "failed")
		close(stop)
		if bad := <-result; len(bad) > 0 {
			t.Errorf("%s: %d requests failed during the deployment, first: %s", broken.dockerfile, len(bad), bad[0])
		}
		t.Logf("%s failed as expected: %v", broken.dockerfile, failed["error"])
		if logs := c.logs(id); !strings.Contains(logs, broken.log) {
			t.Errorf("%s: the log lacks %q:\n%s", broken.dockerfile, broken.log, logs)
		}
		serving()
		c.running(app, first)
	}

	surviveServerKills(t, c, app, func(down time.Duration) {
		t.Helper()
		kill()
		time.Sleep(down)
		kill = serve(t, env, server)
		ready()
	}, serving)
}

// client calls the API with the session cookie.
type client struct {
	t      *testing.T
	http   *http.Client
	cookie string
}

func (c *client) call(method, path string, body any, want int) object {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(c.t.Context(), method, public+"/api/v1"+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if res.StatusCode != want {
		c.t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, data)
	}
	for _, cookie := range res.Cookies() {
		c.cookie = cookie.Name + "=" + cookie.Value
	}
	out := object{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &out); err != nil {
			c.t.Fatalf("%s %s: %v in %q", method, path, err, data)
		}
	}
	return out
}

// finished waits for a deployment to end in the wanted status.
func (c *client) finished(id, want string) object {
	c.t.Helper()
	var d object
	eventually(c.t, 8*time.Minute, "the deployment ends", func() (bool, any) {
		d = c.call("GET", "/deployments/"+id, nil, 200)
		s := d["status"]
		return s == "succeeded" || s == "failed" || s == "cancelled", d
	})
	if d["status"] != want {
		c.t.Fatalf("deployment is %v, want %s: %v\n%s", d["status"], want, d["error"], c.logs(id))
	}
	return d
}

func (c *client) logs(id string) string {
	c.t.Helper()
	var all strings.Builder
	after := 0
	for {
		page := c.call("GET", fmt.Sprintf("/deployments/%s/logs?after_seq=%d", id, after), nil, 200)
		items := page["items"].([]any)
		for _, item := range items {
			all.WriteString(str(item.(object), "content") + "\n")
		}
		if len(items) == 0 {
			return all.String()
		}
		after = int(items[len(items)-1].(object)["seq"].(float64))
	}
}

// running checks that the application runs the given deployment.
func (c *client) running(app, deployment string) {
	c.t.Helper()
	eventually(c.t, time.Minute, "the application is running "+deployment, func() (bool, any) {
		a := c.call("GET", "/applications/"+app, nil, 200)
		active, _ := a["active_deployment"].(object)
		return a["status"] == "running" && active != nil && active["id"] == deployment, a
	})
}

type liveLog struct {
	text      string
	beforeEnd bool // a line arrived while the deployment had not finished
}

// follow subscribes to the log of a deployment on the WebSocket, as the
// dashboard does.
func (c *client) follow(roots *x509.CertPool, deployment string) <-chan liveLog {
	t := c.t
	t.Helper()
	conn, err := tls.Dial("tcp", strings.TrimPrefix(public, "https://"), &tls.Config{RootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	fmt.Fprintf(conn, "GET /api/v1/ws HTTP/1.1\r\nHost: %s:8443\r\nOrigin: %s\r\nCookie: %s\r\n"+
		"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n",
		forgeHost, public, c.cookie, base64.StdEncoding.EncodeToString(make([]byte, 16)))
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket: %s", res.Status)
	}
	// A masked frame with a zero mask carries the payload unchanged.
	send := func(opcode byte, payload []byte) {
		frame := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
		if len(payload) > 125 {
			frame = binary.BigEndian.AppendUint16([]byte{0x80 | opcode, 0x80 | 126}, uint16(len(payload)))
		}
		_, _ = conn.Write(append(append(frame, 0, 0, 0, 0), payload...))
	}
	subscribe, _ := json.Marshal(object{"type": "subscribe", "id": "log", "topic": "deployment.logs", "resource_id": deployment, "after_seq": 0})
	send(1, subscribe)

	out := make(chan liveLog, 1)
	status := c.statusOf(deployment)
	go func() {
		var got liveLog
		defer func() { out <- got }()
		for {
			header := make([]byte, 2)
			if _, err := io.ReadFull(reader, header); err != nil {
				got.text += "read: " + err.Error()
				return
			}
			length := uint64(header[1] & 0x7f)
			if length >= 126 {
				extended := make([]byte, map[uint64]int{126: 2, 127: 8}[length])
				if _, err := io.ReadFull(reader, extended); err != nil {
					return
				}
				length = 0
				for _, b := range extended {
					length = length<<8 | uint64(b)
				}
			}
			payload := make([]byte, length)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			switch header[0] & 0x0f {
			case 9:
				send(10, payload)
			case 1:
				var m struct {
					Type string `json:"type"`
					Data struct {
						Content string `json:"content"`
					} `json:"data"`
				}
				if json.Unmarshal(payload, &m) != nil || m.Type == "error" || m.Type == "end" {
					if m.Type != "end" {
						got.text += string(payload)
					}
					return
				}
				if m.Type == "event" {
					got.text += m.Data.Content + "\n"
					if !got.beforeEnd {
						s := status()
						got.beforeEnd = s != "" && s != "succeeded" && s != "failed"
					}
				}
			case 8:
				return
			}
		}
	}()
	return out
}

// statusOf reads the status of a deployment without failing the test, for use
// outside the test goroutine.
func (c *client) statusOf(deployment string) func() string {
	cookie := c.cookie
	return func() string {
		req, err := http.NewRequest("GET", public+"/api/v1/deployments/"+deployment, nil)
		if err != nil {
			return ""
		}
		req.Header.Set("Cookie", cookie)
		res, err := c.http.Do(req)
		if err != nil {
			return ""
		}
		defer res.Body.Close()
		var d struct{ Status string }
		_ = json.NewDecoder(res.Body).Decode(&d)
		return d.Status
	}
}

// serveDNS answers the application's A record with the server's address.
func serveDNS(t *testing.T) {
	t.Helper()
	conn, err := net.ListenPacket("udp", dnsAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			q := m.Questions[0]
			reply := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: m.ID, Response: true, Authoritative: true, RecursionAvailable: true},
				Questions: m.Questions,
			}
			switch {
			case q.Name.String() != appHost+".":
				reply.RCode = dnsmessage.RCodeNameError
			case q.Type == dnsmessage.TypeA:
				reply.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 1},
					Body:   &dnsmessage.AResource{A: [4]byte(net.ParseIP(serverIP).To4())},
				}}
			}
			if data, err := reply.Pack(); err == nil {
				_, _ = conn.WriteTo(data, from)
			}
		}
	}()
}

// serveProxy terminates TLS for the Control Plane, as the bundled Caddy of a
// production installation does, and trusts its certificate on this host.
func serveProxy(t *testing.T) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "forgecloud e2e"}, DNSNames: []string{forgeHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	trust(t, "forgecloud-e2e-proxy.crt", certificate)

	target, _ := url.Parse("http://127.0.0.1:8080")
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host
		r.SetXForwarded()
	}}
	listener, err := tls.Listen("tcp", "127.0.0.1:8443", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certificate)
	return roots
}

func trust(t *testing.T, name string, certificate []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(trustDir, name), certificate, 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, nil, "update-ca-certificates")
}

// serve runs the Control Plane until the test ends, or until the returned
// function kills it, and prints its log if the test failed.
func serve(t *testing.T, env []string, server string) (kill func()) {
	t.Helper()
	var mu sync.Mutex
	var log bytes.Buffer
	cmd := exec.Command(server, "serve")
	cmd.Env = append(os.Environ(), env...)
	out := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return log.Write(p)
	})
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("server log:\n%s", log.String())
		}
	})
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func need(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("set %s", name)
	}
	return v
}

func output(t *testing.T, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, out, stderr.String())
	}
	t.Logf("%s %s\n%s", name, strings.Join(args, " "), stderr.String())
	return string(out)
}

func run(t *testing.T, env []string, name string, args ...string) {
	t.Helper()
	if out := output(t, env, name, args...); out != "" {
		t.Log(out)
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// str reads a string at a path of object keys.
func str(o object, keys ...string) string {
	for _, k := range keys[:len(keys)-1] {
		o, _ = o[k].(object)
	}
	s, _ := o[keys[len(keys)-1]].(string)
	return s
}

func eventually(t *testing.T, within time.Duration, what string, check func() (bool, any)) {
	t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(time.Second) {
		ok, last := check()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting until %s, last: %v", within, what, last)
		}
	}
}
