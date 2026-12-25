package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/jobs/jobstest"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// configuration writes a valid development configuration and returns its
// variables.
func configuration(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return map[string]string{
		envPublicURL:       "http://localhost:3000",
		envDevMode:         "true",
		envDatabaseURLFile: write("database-url", "postgres://forge@127.0.0.1/forge"),
		envMasterKeyFile:   write("master-key", "1:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))),
		envCADir:           filepath.Join(dir, "ca"),
		envHTTPAddr:        "127.0.0.1:0",
		envAgentAddr:       "127.0.0.1:0",
		envMetricsAddr:     "127.0.0.1:0",
		envInstallDir:      filepath.Dir(write("agent.sh", "#!/bin/sh")),
	}
}

func testApp(env map[string]string) (*app, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return &app{stdout: &stdout, stderr: &stderr, getenv: func(k string) string { return env[k] }}, &stdout, &stderr
}

func TestCommandLine(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"admin"}, {"serve", "now"}} {
		a, _, stderr := testApp(nil)
		if code := a.run(t.Context(), args); code != exitUsage || !strings.Contains(stderr.String(), "Usage:") {
			t.Errorf("%q: exit %d, stderr %q", args, code, stderr)
		}
	}
	a, stdout, _ := testApp(nil)
	if code := a.run(t.Context(), []string{"version"}); code != 0 || strings.TrimSpace(stdout.String()) != version.Version {
		t.Errorf("version: exit %d, %q", code, stdout)
	}
}

func TestConfigurationProblemsAreReportedTogether(t *testing.T) {
	a, _, stderr := testApp(map[string]string{envAgentAddr: "7443", envLogLevel: "loud"})
	if code := a.run(t.Context(), []string{"serve"}); code != exitFailure {
		t.Fatalf("exit %d", code)
	}
	for _, name := range []string{envPublicURL, envDatabaseURLFile, envMasterKeyFile, envCADir, envAgentAddr, envLogLevel} {
		if !strings.Contains(stderr.String(), name) {
			t.Errorf("%s is not reported in %q", name, stderr)
		}
	}
}

func TestPublicURL(t *testing.T) {
	for _, c := range []struct {
		url     string
		devMode bool
		ok      bool
	}{
		{"https://forge.example.com", false, true},
		{"https://forge.example.com/", false, true},
		{"http://forge.example.com", true, false},
		{"http://localhost:3000", true, true},
		{"http://127.0.0.1:3000", true, true},
		{"http://localhost:3000", false, false},
		{"https://user:pass@forge.example.com", false, false},
		{"https://forge.example.com/app", false, false},
		{"ftp://forge.example.com", false, false},
		{"forge.example.com", false, false},
	} {
		a, _, _ := testApp(nil)
		l := a.loader()
		got := l.publicURL(c.url, c.devMode)
		err := l.err()
		if (err == nil) != c.ok || (got != nil) != c.ok {
			t.Errorf("%s with dev mode %t: url %v, error %v", c.url, c.devMode, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "pass") {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}

func TestCreateCA(t *testing.T) {
	env := configuration(t)
	a, stdout, stderr := testApp(env)
	if code := a.run(t.Context(), []string{"admin", "create-ca"}); code != 0 || !strings.Contains(stdout.String(), "Pin: sha256:") {
		t.Fatalf("exit %d, %q %q", code, stdout, stderr)
	}
	stderr.Reset()
	if code := a.run(t.Context(), []string{"admin", "create-ca"}); code != exitFailure || !strings.Contains(stderr.String(), "never replaced") {
		t.Errorf("second run: exit %d, %q", code, stderr)
	}
}

// runningPlane is the wired Control Plane with in-memory stores instead of
// PostgreSQL, serving on loopback ports.
type runningPlane struct {
	t           *testing.T
	api         string
	metrics     string
	users       *identity.Service
	databaseOff atomic.Bool
	stop        context.CancelFunc
	done        chan error
}

func startPlane(t *testing.T) *runningPlane {
	t.Helper()
	env := configuration(t)
	a, _, stderr := testApp(env)
	if code := a.run(t.Context(), []string{"admin", "create-ca"}); code != 0 {
		t.Fatalf("create-ca: %s", stderr)
	}
	cfg, err := a.serveConfig()
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ca.Load(cfg.caDir, secrets.NewBox(cfg.keys), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	l, err := listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)

	r := &runningPlane{t: t, api: "http://" + l.http.Addr().String(), metrics: "http://" + l.metrics.Addr().String(), done: make(chan error, 1)}
	log := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	events := &servertest.AuditLog{}
	accounts := servertest.NewIdentity(events)
	ctx, stop := context.WithCancel(context.Background())
	r.stop = stop
	fleet := servertest.NewServers(events)
	teams := servertest.NewApps(events, fleet)
	queue := jobstest.New()
	p, err := assemble(ctx, cfg, stores{
		projects:     teams,
		applications: teams,
		domains:      teams,
		identity:     accounts,
		servers:      fleet,
		telemetry:    servertest.NewMetrics(),
		audit:        events,
		jobs:         queue,
		logs:         queue,
	}, authority, probes{
		schema: func(context.Context) error {
			if r.databaseOff.Load() {
				return errors.New("database unreachable")
			}
			return nil
		},
		leader: func() bool { return true },
	}, l, log)
	if err != nil {
		t.Fatal(err)
	}
	// Stands in for `admin create-bootstrap-token`, which opens the database.
	r.users, err = identity.NewService(ctx, accounts, identity.NewHasher(identity.DefaultParams, 1),
		audit.NewRecorder(events, log), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	go func() { r.done <- p.run(ctx, l) }()
	t.Cleanup(func() { r.shutdown() })
	return r
}

func (r *runningPlane) shutdown() {
	r.stop()
	select {
	case err, ok := <-r.done:
		if ok && err != nil {
			r.t.Errorf("run: %v", err)
		}
		if ok {
			close(r.done)
		}
	case <-time.After(10 * time.Second):
		r.t.Error("the Control Plane did not stop")
	}
}

// call sends a request and decodes a JSON answer into out, if given.
func (r *runningPlane) call(method, url, cookie string, body any, out any) (int, *http.Response, string) {
	r.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, url, reader)
	if err != nil {
		r.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	if out != nil && res.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			r.t.Fatalf("%s %s: %v in %q", method, url, err, data)
		}
	}
	return res.StatusCode, res, string(data)
}

type serverView struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Metrics *struct {
		CPUPercent float64 `json:"cpu_percent"`
	} `json:"metrics"`
}

var installFlags = regexp.MustCompile(`--server (\S+) --ca-pin (\S+)$`)

// TestControlPlane follows phase 1 through the wiring of the serve command:
// first administrator, server, install command, enrolment, stream and revoke.
func TestControlPlane(t *testing.T) {
	r := startPlane(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		if code, _, body := r.call("GET", r.api+path, "", nil, nil); code != http.StatusOK {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, _, body := r.call("GET", r.api+"/install/agent.sh", "", nil, nil); code != http.StatusOK || body != "#!/bin/sh\n" {
		t.Errorf("installer: %d %q", code, body)
	}

	token, _, err := r.users.CreateBootstrapToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	code, res, body := r.call("POST", r.api+"/api/v1/auth/bootstrap", "", map[string]string{
		"token": token.Expose(), "email": "admin@example.com", "display_name": "Admin", "password": "a long test passphrase",
	}, nil)
	if code != http.StatusCreated || len(res.Cookies()) != 1 {
		t.Fatalf("bootstrap: %d %s", code, body)
	}
	cookie := res.Cookies()[0].Name + "=" + res.Cookies()[0].Value

	var created struct {
		Server     serverView `json:"server"`
		Enrollment struct {
			Token   string `json:"token"`
			Command string `json:"command"`
		} `json:"enrollment"`
	}
	code, _, body = r.call("POST", r.api+"/api/v1/servers", cookie,
		map[string]string{"name": "fra-1", "public_ipv4": "203.0.113.10"}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create server: %d %s", code, body)
	}
	flags := installFlags.FindStringSubmatch(created.Enrollment.Command)
	if flags == nil || !strings.HasPrefix(flags[1], "localhost:") {
		t.Fatalf("install command %q", created.Enrollment.Command)
	}
	agent := enrol(t, flags[1], flags[2], created.Enrollment.Token)
	stream := agent.connect(t)

	url := r.api + "/api/v1/servers/" + created.Server.ID
	var view serverView
	waitFor(t, func() bool {
		r.call("GET", url, cookie, nil, &view)
		return view.Status == "online" && view.Metrics != nil
	})
	if view.Metrics.CPUPercent != 25 {
		t.Errorf("metrics = %+v", view.Metrics)
	}
	_, _, body = r.call("GET", r.metrics+"/metrics", "", nil, nil)
	for _, want := range []string{
		"forgecloud_agents_connected 1",
		`forgecloud_http_request_duration_seconds_count{code="201",method="POST",route="CreateServer"}`,
		"forgecloud_build_info{",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if strings.Contains(body, created.Server.ID) {
		t.Error("a metric label holds a server ID")
	}

	// Revoking closes the stream, since the gateway and the API share it.
	if code, _, body := r.call("POST", url+"/revoke", cookie, nil, nil); code != http.StatusOK {
		t.Fatalf("revoke: %d %s", code, body)
	}
	refused := func(err error) bool {
		c := status.Code(err)
		return c == codes.PermissionDenied || c == codes.Unauthenticated
	}
	if _, err := stream.Recv(); !refused(err) {
		t.Errorf("stream after revoke: %v", err)
	}
	if err := agent.hello(t); !refused(err) {
		t.Errorf("a revoked agent connected again: %v", err)
	}

	r.databaseOff.Store(true)
	if code, _, _ := r.call("GET", r.api+"/readyz", "", nil, nil); code != http.StatusServiceUnavailable {
		t.Errorf("readyz without database: %d", code)
	}
	r.shutdown()
	if conn, err := net.DialTimeout("tcp", strings.TrimPrefix(r.api, "http://"), time.Second); err == nil {
		_ = conn.Close()
		t.Error("the API still listens after shutdown")
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

// protocolAgent speaks the agent protocol directly. The server may not import
// the agent, whose own behaviour test/integration covers.
type protocolAgent struct {
	client agentv1.AgentServiceClient
}

func enrol(t *testing.T, server, pin, token string) protocolAgent {
	t.Helper()
	host, _, err := net.SplitHostPort(server)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(config *tls.Config) *grpc.ClientConn {
		config.MinVersion, config.ServerName = tls.VersionTLS13, host
		conn, err := grpc.NewClient("dns:///"+server, grpc.WithTransportCredentials(credentials.NewTLS(config)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	pinned := dial(&tls.Config{InsecureSkipVerify: true, VerifyConnection: func(state tls.ConnectionState) error {
		raw := make([][]byte, len(state.PeerCertificates))
		for i, c := range state.PeerCertificates {
			raw[i] = c.Raw
		}
		_, err := pki.VerifyPinnedChain(raw, pin, host, time.Now())
		return err
	}})

	key, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := agentv1.NewEnrollmentServiceClient(pinned).Enroll(t.Context(), &agentv1.EnrollRequest{
		Token: token, CsrDer: csr, Agent: agentInfo(),
	})
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	roots := x509.NewCertPool()
	for _, der := range enrolled.CaBundleDer {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		roots.AddCert(cert)
	}
	certificate := tls.Certificate{Certificate: [][]byte{enrolled.CertificateDer}, PrivateKey: key}
	return protocolAgent{client: agentv1.NewAgentServiceClient(dial(&tls.Config{
		RootCAs: roots, Certificates: []tls.Certificate{certificate},
	}))}
}

func agentInfo() *agentv1.AgentInfo {
	return &agentv1.AgentInfo{
		AgentVersion: "test", ProtocolMajor: version.ProtocolMajor, ProtocolMinor: version.ProtocolMinor,
		Hostname: "vps-1", Os: "Ubuntu 24.04 LTS", Arch: "amd64", CpuCount: 2,
	}
}

// hello opens a stream, introduces the agent and returns the first answer's
// error.
func (p protocolAgent) hello(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	stream, err := p.client.Connect(ctx)
	if err != nil {
		return err
	}
	// A refused stream fails Send with EOF, and Recv then holds the reason.
	_ = stream.Send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{Info: agentInfo()}}})
	_, err = stream.Recv()
	return err
}

// connect opens the stream, introduces the agent and sends one heartbeat.
func (p protocolAgent) connect(t *testing.T) grpc.BidiStreamingClient[agentv1.AgentMessage, agentv1.ControlMessage] {
	t.Helper()
	stream, err := p.client.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	send := func(m *agentv1.AgentMessage) {
		if err := stream.Send(m); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{Info: agentInfo()}}})
	welcome, err := stream.Recv()
	if err != nil || welcome.GetWelcome() == nil {
		t.Fatalf("welcome: %v %v", welcome, err)
	}
	send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{
		SampledAt: timestamppb.Now(),
		Host: &agentv1.HostMetrics{CpuPercent: 25, MemoryUsedBytes: 1 << 30, MemoryTotalBytes: 4 << 30,
			DiskUsedBytes: 1 << 30, DiskTotalBytes: 8 << 30},
		DockerAvailable: true,
	}}})
	return stream
}
