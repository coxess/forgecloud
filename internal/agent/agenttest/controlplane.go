// Package agenttest is a fake Control Plane and a faulty network, so that the
// agent is tested against real gRPC and TLS. The agent itself never imports it.
package agenttest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// ControlPlane serves the enrolment and agent services on a loopback port. It
// behaves as docs/02-architecture/agent-protocol.md says the real one does, and
// lets a test misbehave on purpose. Set the fields before agents connect.
type ControlPlane struct {
	// Addr is the gateway as host:port.
	Addr string
	// Pin identifies the CA to an enrolling agent.
	Pin string

	// Validity of the agent certificates to issue, relative to now.
	CertNotBefore, CertNotAfter time.Duration
	// EditResponse may damage an enrolment or renewal response.
	EditResponse func(certDER *[]byte, bundle *[][]byte, serverID *string)
	// ConnectError, when it returns an error, refuses a stream with it.
	ConnectError func() error
	// RenewError refuses renewals.
	RenewError error

	ca      *x509.Certificate
	caKey   *ecdsa.PrivateKey
	gateway tls.Certificate
	server  *grpc.Server

	mu       sync.Mutex
	tokens   map[string]string // unused token to server ID
	revoked  map[string]bool   // server IDs
	enrolled []*agentv1.EnrollRequest
	renewals []string // server ID per renewal
	refused  []codes.Code

	sessions chan *Session
}

// Session is one accepted agent stream.
type Session struct {
	ServerID string
	Serial   string // of the client certificate
	Hello    *agentv1.Hello
	// Messages receives everything after Hello. It is closed when the agent's
	// side ends.
	Messages chan *agentv1.AgentMessage

	send chan *agentv1.ControlMessage
	end  chan error
	done chan struct{}
	err  error
}

// Send queues a message for the agent.
func (s *Session) Send(msg *agentv1.ControlMessage) {
	select {
	case s.send <- msg:
	case <-s.done:
	}
}

// End closes the stream with err, which may be nil.
func (s *Session) End(err error) {
	select {
	case s.end <- err:
	case <-s.done:
	}
}

// Done is closed when the stream is over, after which Err is valid.
func (s *Session) Done() <-chan struct{} { return s.done }

// Err is what ended the stream on the server side, nil for a clean close.
func (s *Session) Err() error { return s.err }

// New starts a Control Plane on 127.0.0.1 and stops it when the test ends.
func New(t testing.TB) *ControlPlane {
	t.Helper()
	cp := &ControlPlane{
		CertNotBefore: -5 * time.Minute,
		CertNotAfter:  pki.AgentCertificateLifetime,
		tokens:        map[string]string{},
		revoked:       map[string]bool{},
		sessions:      make(chan *Session, 64),
	}
	var err error
	if cp.caKey, err = pki.GenerateKey(); err != nil {
		t.Fatal(err)
	}
	// Valid from long ago, so that tests can move clocks back.
	cp.ca = sign(t, &x509.Certificate{
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-365 * 24 * time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}, nil, cp.caKey, cp.caKey)
	cp.Pin = pki.Pin(cp.ca)

	key, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	leaf := sign(t, &x509.Certificate{
		NotBefore:   time.Now().Add(-365 * 24 * time.Hour),
		NotAfter:    time.Now().Add(90 * 24 * time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, cp.ca, key, cp.caKey)
	cp.gateway = tls.Certificate{Certificate: [][]byte{leaf.Raw, cp.ca.Raw}, PrivateKey: key}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cp.Addr = listener.Addr().String()
	cp.serve(listener)
	t.Cleanup(cp.Stop)
	return cp
}

// CA returns the CA certificate.
func (cp *ControlPlane) CA() *x509.Certificate { return cp.ca }

// Issue signs a client certificate for pub with any validity, to set up
// identities that enrolment would never hand out.
func (cp *ControlPlane) Issue(t testing.TB, pub crypto.PublicKey, serverID string, notBefore, notAfter time.Time) []byte {
	t.Helper()
	der, err := cp.sign(pub, serverID, notBefore, notAfter)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func (cp *ControlPlane) sign(pub crypto.PublicKey, serverID string, notBefore, notAfter time.Time) ([]byte, error) {
	template := &x509.Certificate{
		SerialNumber: serial(),
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{pki.ServerURI(serverID)},
	}
	return x509.CreateCertificate(rand.Reader, template, cp.ca, pub, cp.caKey)
}

func (cp *ControlPlane) serve(listener net.Listener) {
	pool := x509.NewCertPool()
	pool.AddCert(cp.ca)
	server := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{cp.gateway},
			ClientAuth:   tls.VerifyClientCertIfGiven,
			ClientCAs:    pool,
		})),
		// The real server must allow the agent's ping rate of one per 30 s.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second}),
	)
	agentv1.RegisterEnrollmentServiceServer(server, &enrolment{cp: cp})
	agentv1.RegisterAgentServiceServer(server, &agents{cp: cp})
	cp.server = server
	go func() { _ = server.Serve(listener) }()
}

// Stop cuts every stream and closes the port.
func (cp *ControlPlane) Stop() { cp.server.Stop() }

// Restart listens on the same address again, after Stop.
func (cp *ControlPlane) Restart(t testing.TB) {
	t.Helper()
	listener, err := net.Listen("tcp", cp.Addr)
	if err != nil {
		t.Fatal(err)
	}
	cp.serve(listener)
}

// AddToken creates a single-use enrolment token for a server.
func (cp *ControlPlane) AddToken(serverID string) string {
	body := rand.Text() + rand.Text()
	token := "fce_" + body[:43]
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.tokens[token] = serverID
	return token
}

// Revoke makes every certificate of the server unacceptable.
func (cp *ControlPlane) Revoke(serverID string) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.revoked[serverID] = true
}

// Enrolments returns the accepted enrolment requests.
func (cp *ControlPlane) Enrolments() []*agentv1.EnrollRequest {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]*agentv1.EnrollRequest(nil), cp.enrolled...)
}

// Renewals returns the server ID of each certificate renewal.
func (cp *ControlPlane) Renewals() []string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]string(nil), cp.renewals...)
}

// Refusals returns the codes of the streams that were refused.
func (cp *ControlPlane) Refusals() []codes.Code {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]codes.Code(nil), cp.refused...)
}

// Accept waits for the next stream that was welcomed.
func (cp *ControlPlane) Accept(t testing.TB, within time.Duration) *Session {
	t.Helper()
	select {
	case s := <-cp.sessions:
		return s
	case <-time.After(within):
		t.Fatalf("no agent stream within %v", within)
		return nil
	}
}

func (cp *ControlPlane) certificate(csrDER []byte, serverID string) (certDER []byte, bundle [][]byte, id string, notAfter time.Time, err error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err == nil {
		err = csr.CheckSignature()
	}
	if err != nil {
		return nil, nil, "", time.Time{}, status.Error(codes.InvalidArgument, "bad certificate request")
	}
	notAfter = time.Now().Add(cp.CertNotAfter)
	certDER, err = cp.sign(csr.PublicKey, serverID, time.Now().Add(cp.CertNotBefore), notAfter)
	if err != nil {
		return nil, nil, "", time.Time{}, err
	}
	bundle, id = [][]byte{cp.ca.Raw}, serverID
	if cp.EditResponse != nil {
		cp.EditResponse(&certDER, &bundle, &id)
	}
	return certDER, bundle, id, notAfter, nil
}

type enrolment struct {
	agentv1.UnimplementedEnrollmentServiceServer
	cp *ControlPlane
}

func (e *enrolment) Enroll(_ context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	if err := checkProtocol(req.GetAgent()); err != nil {
		return nil, err
	}
	cp := e.cp
	cp.mu.Lock()
	serverID, ok := cp.tokens[req.GetToken()]
	delete(cp.tokens, req.GetToken())
	if ok {
		cp.enrolled = append(cp.enrolled, req)
	}
	cp.mu.Unlock()
	if !ok {
		return nil, status.Error(codes.PermissionDenied, "enrolment token refused")
	}
	certDER, bundle, id, notAfter, err := cp.certificate(req.GetCsrDer(), serverID)
	if err != nil {
		return nil, err
	}
	return &agentv1.EnrollResponse{ServerId: id, CertificateDer: certDER, CaBundleDer: bundle, NotAfter: timestamppb.New(notAfter)}, nil
}

type agents struct {
	agentv1.UnimplementedAgentServiceServer
	cp *ControlPlane
}

// authenticate is the interceptor rule of the real server: a valid client
// certificate, and a server that is not revoked.
func (a *agents) authenticate(ctx context.Context) (serverID, certSerial string, err error) {
	refuse := status.Error(codes.Unauthenticated, "client certificate refused")
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", "", refuse
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 {
		return "", "", refuse
	}
	leaf := info.State.VerifiedChains[0][0]
	serverID, err = pki.ServerIDFromCertificate(leaf)
	if err != nil {
		return "", "", refuse
	}
	a.cp.mu.Lock()
	defer a.cp.mu.Unlock()
	if a.cp.revoked[serverID] {
		return "", "", refuse
	}
	return serverID, leaf.SerialNumber.Text(16), nil
}

func (a *agents) refuse(err error) error {
	a.cp.mu.Lock()
	defer a.cp.mu.Unlock()
	a.cp.refused = append(a.cp.refused, status.Code(err))
	return err
}

func (a *agents) Connect(stream grpc.BidiStreamingServer[agentv1.AgentMessage, agentv1.ControlMessage]) error {
	serverID, certSerial, err := a.authenticate(stream.Context())
	if err != nil {
		return a.refuse(err)
	}
	if a.cp.ConnectError != nil {
		if err := a.cp.ConnectError(); err != nil {
			return a.refuse(err)
		}
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil {
		return a.refuse(status.Error(codes.InvalidArgument, "the first message must be Hello"))
	}
	if err := checkProtocol(hello.GetInfo()); err != nil {
		return a.refuse(err)
	}
	s := &Session{
		ServerID: serverID, Serial: certSerial, Hello: hello,
		Messages: make(chan *agentv1.AgentMessage, 1024),
		send:     make(chan *agentv1.ControlMessage),
		end:      make(chan error),
		done:     make(chan struct{}),
	}
	defer close(s.done)
	welcome := &agentv1.Welcome{ServerTime: timestamppb.Now()}
	if err := stream.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_Welcome{Welcome: welcome}}); err != nil {
		return err
	}
	received := make(chan error, 1)
	go func() {
		defer close(s.Messages)
		for {
			msg, err := stream.Recv()
			if err != nil {
				received <- err
				return
			}
			select {
			case s.Messages <- msg:
			default: // a test that does not read must not stall the agent
			}
		}
	}()
	a.cp.sessions <- s
	for {
		select {
		case msg := <-s.send:
			if err := stream.Send(msg); err != nil {
				s.err = err
				return err
			}
		case err := <-s.end:
			s.err = err
			return err
		case err := <-received:
			if errors.Is(err, io.EOF) {
				return nil
			}
			s.err = err
			return err
		}
	}
}

func (a *agents) RenewCertificate(ctx context.Context, req *agentv1.RenewRequest) (*agentv1.RenewResponse, error) {
	serverID, _, err := a.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	if a.cp.RenewError != nil {
		return nil, a.cp.RenewError
	}
	certDER, bundle, _, notAfter, err := a.cp.certificate(req.GetCsrDer(), serverID)
	if err != nil {
		return nil, err
	}
	a.cp.mu.Lock()
	a.cp.renewals = append(a.cp.renewals, serverID)
	a.cp.mu.Unlock()
	return &agentv1.RenewResponse{CertificateDer: certDER, CaBundleDer: bundle, NotAfter: timestamppb.New(notAfter)}, nil
}

// UploadLogs acknowledges every batch.
func (a *agents) UploadLogs(stream grpc.BidiStreamingServer[agentv1.LogBatch, agentv1.LogAck]) error {
	if _, _, err := a.authenticate(stream.Context()); err != nil {
		return err
	}
	for {
		batch, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		ack := &agentv1.LogAck{Seq: batch.GetFirstSeq() + uint64(len(batch.GetLines())) - 1}
		if id := batch.GetTailId(); id != "" {
			ack.Source = &agentv1.LogAck_TailId{TailId: id}
		} else {
			ack.Source = &agentv1.LogAck_JobId{JobId: batch.GetJobId()}
		}
		if err := stream.Send(ack); err != nil {
			return err
		}
	}
}

// checkProtocol refuses an unknown major version, as the real gateway does.
func checkProtocol(info *agentv1.AgentInfo) error {
	if info.GetProtocolMajor() != version.ProtocolMajor {
		return status.Errorf(codes.FailedPrecondition, "unsupported protocol major version %d", info.GetProtocolMajor())
	}
	return nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		panic(err)
	}
	return n
}

// sign creates a certificate. A nil parent makes it self-signed.
func sign(t testing.TB, template, parent *x509.Certificate, key, signer *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	template.SerialNumber = serial()
	if parent == nil {
		parent = template
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
