package gateway_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/gateway/gatewaytest"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const host = "127.0.0.1"

// identity is what an enrolled agent holds.
type identity struct {
	serverID string
	key      *ecdsa.PrivateKey
	leaf     *x509.Certificate
	roots    *x509.CertPool
}

type connectStream = grpc.BidiStreamingClient[agentv1.AgentMessage, agentv1.ControlMessage]

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func dial(t *testing.T, g *gatewaytest.Gateway, cfg *tls.Config) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///"+g.Addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// pinned is the TLS setup of an agent that enrols: only the CA pin is known.
func pinned(g *gatewaytest.Gateway) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         host,
		Time:               g.Now,
		InsecureSkipVerify: true, // replaced by the pin check
		VerifyConnection: func(state tls.ConnectionState) error {
			raw := make([][]byte, len(state.PeerCertificates))
			for i, c := range state.PeerCertificates {
				raw[i] = c.Raw
			}
			_, err := pki.VerifyPinnedChain(raw, g.Pin, host, g.Now())
			return err
		},
	}
}

// mutual is the TLS setup of an enrolled agent. It offers its certificate
// whatever the server asks for, as the agent does.
func mutual(g *gatewaytest.Gateway, id *identity) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: host,
		Time:       g.Now,
		RootCAs:    id.roots,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &tls.Certificate{Certificate: [][]byte{id.leaf.Raw}, PrivateKey: id.key}, nil
		},
	}
}

func info() *agentv1.AgentInfo {
	return &agentv1.AgentInfo{
		AgentVersion: "0.1.0", ProtocolMajor: 1, Hostname: "fra-1", Os: "Ubuntu 24.04",
		Arch: "arm64", Kernel: "6.8.0", DockerVersion: "29.0.0", CpuCount: 4,
	}
}

func newKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, csr
}

func enrolRequest(t *testing.T, g *gatewaytest.Gateway, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	t.Helper()
	return agentv1.NewEnrollmentServiceClient(dial(t, g, pinned(g))).Enroll(testContext(t), req)
}

func parse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func newIdentity(t *testing.T, key *ecdsa.PrivateKey, serverID string, certDER []byte, bundle [][]byte) *identity {
	t.Helper()
	roots := x509.NewCertPool()
	for _, der := range bundle {
		roots.AddCert(parse(t, der))
	}
	return &identity{serverID: serverID, key: key, leaf: parse(t, certDER), roots: roots}
}

func enroll(t *testing.T, g *gatewaytest.Gateway, token secret.String) *identity {
	t.Helper()
	key, csr := newKey(t)
	res, err := enrolRequest(t, g, &agentv1.EnrollRequest{Token: token.Expose(), CsrDer: csr, Agent: info()})
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	return newIdentity(t, key, res.GetServerId(), res.GetCertificateDer(), res.GetCaBundleDer())
}

// enrolled registers a server and enrols its agent.
func enrolled(t *testing.T, g *gatewaytest.Gateway, name string) (uuid.UUID, *identity) {
	t.Helper()
	id, token := g.AddServer(t, name)
	return id, enroll(t, g, token)
}

func client(t *testing.T, g *gatewaytest.Gateway, id *identity) agentv1.AgentServiceClient {
	t.Helper()
	return agentv1.NewAgentServiceClient(dial(t, g, mutual(g, id)))
}

// open sends Hello on a new stream and waits for Welcome.
func open(t *testing.T, c agentv1.AgentServiceClient, hello *agentv1.Hello) (connectStream, error) {
	t.Helper()
	stream, err := c.Connect(testContext(t))
	if err != nil {
		return nil, err
	}
	// A failed Send only says that the stream is over. Recv has the reason.
	_ = stream.Send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_Hello{Hello: hello}})
	msg, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	if msg.GetWelcome() == nil {
		t.Fatalf("first message = %v, want Welcome", msg)
	}
	return stream, nil
}

func connect(t *testing.T, g *gatewaytest.Gateway, id *identity) connectStream {
	t.Helper()
	stream, err := open(t, client(t, g, id), &agentv1.Hello{Info: info()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return stream
}

func connectCode(t *testing.T, g *gatewaytest.Gateway, id *identity) codes.Code {
	t.Helper()
	_, err := open(t, client(t, g, id), &agentv1.Hello{Info: info()})
	return status.Code(err)
}

// ended reads a stream to its end.
func ended(stream connectStream) (codes.Code, []*agentv1.ControlMessage) {
	var messages []*agentv1.ControlMessage
	for {
		msg, err := stream.Recv()
		if err != nil {
			return status.Code(err), messages
		}
		messages = append(messages, msg)
	}
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Errorf("code = %v (%v), want %v", got, err, want)
	}
}

func wantEnd(t *testing.T, stream connectStream, want codes.Code) {
	t.Helper()
	if got, _ := ended(stream); got != want {
		t.Errorf("stream ended with %v, want %v", got, want)
	}
}

func send(t *testing.T, stream connectStream, msg *agentv1.AgentMessage) {
	t.Helper()
	if err := stream.Send(msg); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func heartbeat(host *agentv1.HostMetrics) *agentv1.AgentMessage {
	return &agentv1.AgentMessage{Body: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{Host: host}}}
}

func TestEnrolConnectHeartbeat(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	if id.serverID != serverID.String() {
		t.Errorf("server id = %s, want %s", id.serverID, serverID)
	}
	if name, err := pki.ServerIDFromCertificate(id.leaf); err != nil || name != serverID.String() {
		t.Errorf("certificate identity = %q, %v", name, err)
	}
	if status := g.Server(t, serverID).Status; status != servers.Pending {
		t.Errorf("status before connecting = %s", status)
	}

	stream := connect(t, g, id)
	g.WaitStatus(t, serverID, servers.Online, 5*time.Second)
	if host := g.Store.HostInfo(serverID); host.Hostname != "fra-1" || host.CPUCount != 4 || host.DockerVersion != "29.0.0" {
		t.Errorf("host info = %+v", host)
	}
	connectedAt := *g.Server(t, serverID).LastSeenAt

	send(t, stream, heartbeat(&agentv1.HostMetrics{CpuPercent: 12.5, MemoryUsedBytes: 2 << 30, MemoryTotalBytes: 8 << 30, DiskUsedBytes: 1 << 63, DiskTotalBytes: 80 << 30}))
	g.Wait(t, 5*time.Second, "metrics stored", func() bool { return len(g.Metrics.Rows(serverID)) == 1 })
	view := g.View(t, serverID)
	if view.Metrics == nil || view.Metrics.CPUPercent != 12.5 || view.Metrics.MemoryTotalBytes != 8<<30 || view.Metrics.DiskUsedBytes <= 0 {
		t.Errorf("metrics = %+v", view.Metrics)
	}
	if !view.LastSeenAt.After(connectedAt) || view.AgentVersion != "0.1.0" {
		t.Errorf("last seen %v after %v, agent %q", view.LastSeenAt, connectedAt, view.AgentVersion)
	}
}

func TestHeartbeatWithoutMetricsKeepsAlive(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)
	before := *g.Server(t, serverID).LastSeenAt
	g.Advance(time.Second)
	send(t, stream, heartbeat(nil))
	g.Wait(t, 5*time.Second, "heartbeat recorded", func() bool { return g.Server(t, serverID).LastSeenAt.After(before) })
	if view := g.View(t, serverID); view.Metrics != nil {
		t.Errorf("metrics = %+v, want none", view.Metrics)
	}
}

func TestCertificateRequiredExceptForEnrolment(t *testing.T) {
	g := gatewaytest.Start(t)
	_, id := enrolled(t, g, "fra-1")

	// No certificate: the TLS handshake succeeds, the interceptor refuses.
	cfg := mutual(g, id)
	cfg.GetClientCertificate = nil
	anonymous := agentv1.NewAgentServiceClient(dial(t, g, cfg))
	ctx := testContext(t)
	_, err := open(t, anonymous, &agentv1.Hello{Info: info()})
	wantCode(t, err, codes.Unauthenticated)
	_, err = anonymous.RenewCertificate(ctx, &agentv1.RenewRequest{})
	wantCode(t, err, codes.Unauthenticated)
	logs, err := anonymous.UploadLogs(ctx)
	if err == nil {
		_, err = logs.Recv()
	}
	wantCode(t, err, codes.Unauthenticated)

	// TLS older than 1.3 is refused.
	old := pinned(g)
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	_, err = agentv1.NewEnrollmentServiceClient(dial(t, g, old)).Enroll(ctx, &agentv1.EnrollRequest{})
	wantCode(t, err, codes.Unavailable)
}

func TestForeignAndExpiredCertificatesAreRefused(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")

	ring, err := secrets.ParseKeyring(secret.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="))
	if err != nil {
		t.Fatal(err)
	}
	other, err := ca.Create(t.TempDir(), secrets.NewBox(ring), g.Now)
	if err != nil {
		t.Fatal(err)
	}
	key, csr := newKey(t)
	forged, err := other.IssueAgent(csr, serverID.String())
	if err != nil {
		t.Fatal(err)
	}
	foreign := &identity{serverID: id.serverID, key: key, leaf: parse(t, forged.DER), roots: id.roots}
	if code := connectCode(t, g, foreign); code != codes.Unavailable {
		t.Errorf("foreign certificate: %v, want the handshake to fail", code)
	}

	open := client(t, g, id)
	if _, err := open.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr}); err != nil {
		t.Fatalf("renew while valid: %v", err)
	}
	g.Advance(pki.AgentCertificateLifetime + time.Hour)
	// A connection made while valid does not outlive the certificate.
	_, err = open.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr})
	wantCode(t, err, codes.Unauthenticated)
	if code := connectCode(t, g, id); code != codes.Unavailable {
		t.Errorf("expired certificate: %v, want the handshake to fail", code)
	}
}

func TestEnrolmentTokens(t *testing.T) {
	g := gatewaytest.Start(t)
	_, csr := newKey(t)
	request := func(token string) error {
		_, err := enrolRequest(t, g, &agentv1.EnrollRequest{Token: token, CsrDer: csr, Agent: info()})
		return err
	}

	_, used := g.AddServer(t, "used")
	enroll(t, g, used)
	wantCode(t, request(used.Expose()), codes.PermissionDenied)
	wantCode(t, request("fce_"+strings.Repeat("A", 43)), codes.PermissionDenied)
	wantCode(t, request("not a token"), codes.PermissionDenied)

	_, expiring := g.AddServer(t, "expired")
	g.Advance(servers.EnrollmentTokenLifetime + time.Second)
	wantCode(t, request(expiring.Expose()), codes.PermissionDenied)

	failures := 0
	for _, e := range g.Audit.Find("server.enroll") {
		if e.Outcome == "failure" {
			failures++
			if e.IP.String() != host {
				t.Errorf("audit address = %v", e.IP)
			}
		}
	}
	if failures != 4 {
		t.Errorf("%d refused enrolments were audited, want 4", failures)
	}
}

func TestEnrolmentTokenWorksOnce(t *testing.T) {
	g := gatewaytest.Start(t)
	_, token := g.AddServer(t, "fra-1")
	results := make(chan codes.Code, 5)
	var wg sync.WaitGroup
	for range cap(results) {
		_, csr := newKey(t)
		client := agentv1.NewEnrollmentServiceClient(dial(t, g, pinned(g)))
		ctx := testContext(t)
		wg.Go(func() {
			_, err := client.Enroll(ctx, &agentv1.EnrollRequest{Token: token.Expose(), CsrDer: csr, Agent: info()})
			results <- status.Code(err)
		})
	}
	wg.Wait()
	close(results)
	got := map[codes.Code]int{}
	for code := range results {
		got[code]++
	}
	if got[codes.OK] != 1 || got[codes.PermissionDenied] != 4 {
		t.Errorf("results = %v", got)
	}
}

func TestEnrolmentKeepsTheTokenOnRefusal(t *testing.T) {
	g := gatewaytest.Start(t)
	_, token := g.AddServer(t, "fra-1")
	_, csr := newKey(t)

	newer := info()
	newer.ProtocolMajor = 2
	_, err := enrolRequest(t, g, &agentv1.EnrollRequest{Token: token.Expose(), CsrDer: csr, Agent: newer})
	wantCode(t, err, codes.FailedPrecondition)
	_, err = enrolRequest(t, g, &agentv1.EnrollRequest{Token: token.Expose(), CsrDer: []byte("junk"), Agent: info()})
	wantCode(t, err, codes.InvalidArgument)
	enroll(t, g, token)
}

func TestEnrolmentIsRateLimited(t *testing.T) {
	g := gatewaytest.Start(t)
	conn := dial(t, g, pinned(g))
	client := agentv1.NewEnrollmentServiceClient(conn)
	request := func() error {
		_, err := client.Enroll(testContext(t), &agentv1.EnrollRequest{Token: "junk", Agent: info()})
		return err
	}
	for range 10 {
		wantCode(t, request(), codes.PermissionDenied)
	}
	wantCode(t, request(), codes.ResourceExhausted)
	g.Advance(time.Minute)
	wantCode(t, request(), codes.PermissionDenied)
}

func TestStreamRules(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	c := client(t, g, id)

	newer := info()
	newer.ProtocolMajor = 2
	_, err := open(t, c, &agentv1.Hello{Info: newer})
	wantCode(t, err, codes.FailedPrecondition)

	stream, err := c.Connect(testContext(t))
	if err != nil {
		t.Fatal(err)
	}
	send(t, stream, heartbeat(nil))
	wantEnd(t, stream, codes.InvalidArgument)

	huge := info()
	huge.Hostname = strings.Repeat("a", 5<<20)
	_, err = open(t, c, &agentv1.Hello{Info: huge})
	wantCode(t, err, codes.ResourceExhausted)
	if status := g.Server(t, serverID).Status; status != servers.Pending {
		t.Errorf("status after refused streams = %s", status)
	}

	again := connect(t, g, id)
	send(t, again, &agentv1.AgentMessage{Body: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{Info: info()}}})
	wantEnd(t, again, codes.InvalidArgument)
}

func TestResultsAreAcknowledgedAndRoutesRecorded(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)

	send(t, stream, &agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobResult{JobResult: &agentv1.JobResult{JobId: "job-1"}}})
	msg, err := stream.Recv()
	if err != nil || msg.GetResultAck().GetJobId() != "job-1" {
		t.Errorf("answer = %v, %v", msg, err)
	}
	send(t, stream, &agentv1.AgentMessage{Body: &agentv1.AgentMessage_RoutesApplied{
		RoutesApplied: &agentv1.RoutesApplied{Generation: 3, Error: "no caddy"},
	}})
	g.Wait(t, 5*time.Second, "routes recorded", func() bool { return g.Server(t, serverID).RoutesError == "no caddy" })
}

func TestNewerStreamReplacesTheOlderOne(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	first := connect(t, g, id)
	second := connect(t, g, id)
	wantEnd(t, first, codes.Aborted)
	if !g.Registry.Connected(serverID) || g.Registry.Count() != 1 {
		t.Error("the newer stream is not registered")
	}
	send(t, second, heartbeat(&agentv1.HostMetrics{CpuPercent: 1}))
	g.Wait(t, 5*time.Second, "heartbeat on the newer stream", func() bool { return len(g.Metrics.Rows(serverID)) == 1 })

	// Closing the stream removes it. The server stays online until it is silent.
	if err := second.CloseSend(); err != nil {
		t.Fatal(err)
	}
	wantEnd(t, second, codes.Unknown) // io.EOF, a clean end
	g.Wait(t, 5*time.Second, "stream removed", func() bool { return !g.Registry.Connected(serverID) })
	if status := g.Server(t, serverID).Status; status != servers.Online {
		t.Errorf("status = %s", status)
	}
}

func TestSilentAgentIsMarkedOffline(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)

	g.Advance(servers.SilenceTimeout - time.Second)
	g.Sweep(t)
	if status := g.Server(t, serverID).Status; status != servers.Online {
		t.Fatalf("status before the timeout = %s", status)
	}
	g.Advance(2 * time.Second)
	g.Sweep(t)
	wantEnd(t, stream, codes.Unavailable)
	if status := g.Server(t, serverID).Status; status != servers.Offline {
		t.Errorf("status = %s", status)
	}
	connect(t, g, id)
	g.WaitStatus(t, serverID, servers.Online, 5*time.Second)
}

func TestRevocationClosesTheStreamAtOnce(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)
	g.Revoke(t, serverID)
	wantEnd(t, stream, codes.Unauthenticated)
	if code := connectCode(t, g, id); code != codes.Unauthenticated {
		t.Errorf("reconnect: %v", code)
	}
	_, csr := newKey(t)
	_, err := client(t, g, id).RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr})
	wantCode(t, err, codes.Unauthenticated)

	// A new token enrols the server again, with a new identity.
	fresh := enroll(t, g, g.NewToken(t, serverID))
	connect(t, g, fresh)
	g.WaitStatus(t, serverID, servers.Online, 5*time.Second)
}

func TestReEnrolmentAndDeletionEndTheOldIdentity(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, old := enrolled(t, g, "fra-1")
	stream := connect(t, g, old)

	fresh := enroll(t, g, g.NewToken(t, serverID))
	wantEnd(t, stream, codes.Unauthenticated)
	if code := connectCode(t, g, old); code != codes.Unauthenticated {
		t.Errorf("old identity: %v", code)
	}

	current := connect(t, g, fresh)
	if err := g.Servers.Delete(testContext(t), g.Admin, serverID); err != nil {
		t.Fatal(err)
	}
	wantEnd(t, current, codes.Unauthenticated)
	if code := connectCode(t, g, fresh); code != codes.Unauthenticated {
		t.Errorf("deleted server: %v", code)
	}
}

func TestRenewal(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	c := client(t, g, id)
	_, err := c.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: []byte("junk")})
	wantCode(t, err, codes.InvalidArgument)

	key, csr := newKey(t)
	res, err := c.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr})
	if err != nil {
		t.Fatal(err)
	}
	renewed := newIdentity(t, key, id.serverID, res.GetCertificateDer(), res.GetCaBundleDer())
	if name, err := pki.ServerIDFromCertificate(renewed.leaf); err != nil || name != serverID.String() {
		t.Errorf("renewed identity = %q, %v", name, err)
	}
	if !renewed.leaf.NotAfter.Equal(res.GetNotAfter().AsTime()) {
		t.Errorf("not_after = %v, certificate %v", res.GetNotAfter().AsTime(), renewed.leaf.NotAfter)
	}
	connect(t, g, renewed)
	// The previous certificate keeps working in case the new one was not saved.
	connect(t, g, id)

	for range 8 {
		if _, err := c.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = c.RenewCertificate(testContext(t), &agentv1.RenewRequest{CsrDer: csr})
	wantCode(t, err, codes.ResourceExhausted)
}

func TestDatabaseFailureIsUnavailable(t *testing.T) {
	g := gatewaytest.Start(t)
	_, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)
	g.Store.Fail(errors.New("connection refused"))
	send(t, stream, heartbeat(nil))
	wantEnd(t, stream, codes.Unavailable)
	if code := connectCode(t, g, id); code != codes.Unavailable {
		t.Errorf("connect without a database: %v", code)
	}
	g.Store.Fail(nil)
	connect(t, g, id)
}

func TestShutdownTellsAgentsToReconnect(t *testing.T) {
	g := gatewaytest.Start(t)
	serverID, id := enrolled(t, g, "fra-1")
	stream := connect(t, g, id)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		g.Stop()
	}()
	code, messages := ended(stream)
	if code != codes.Unavailable || len(messages) != 1 || messages[0].GetReconnect() == nil {
		t.Errorf("shutdown: %v after %v", code, messages)
	}
	<-stopped

	g.Restart(t)
	connect(t, g, id)
	g.WaitStatus(t, serverID, servers.Online, 5*time.Second)
}

func TestGatewayCertificateIsRenewed(t *testing.T) {
	g := gatewaytest.Start(t)
	var notAfter []time.Time
	for range 2 {
		cfg := pinned(g)
		check := cfg.VerifyConnection
		cfg.VerifyConnection = func(state tls.ConnectionState) error {
			notAfter = append(notAfter, state.PeerCertificates[0].NotAfter)
			return check(state)
		}
		_, err := agentv1.NewEnrollmentServiceClient(dial(t, g, cfg)).Enroll(testContext(t), &agentv1.EnrollRequest{Agent: info()})
		wantCode(t, err, codes.PermissionDenied)
		g.Advance(ca.GatewayCertificateLifetime * 2 / 3)
	}
	if len(notAfter) < 2 || !notAfter[len(notAfter)-1].After(notAfter[0]) {
		t.Errorf("gateway certificates expire %v", notAfter)
	}
}
