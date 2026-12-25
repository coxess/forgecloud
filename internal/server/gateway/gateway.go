// Package gateway is the gRPC endpoint of the agents and the registry of
// connected ones. It follows docs/02-architecture/agent-protocol.md: TLS 1.3,
// with a client certificate on every method except enrolment.
package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/ratelimit"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/shared/pki"
)

const (
	// maxMessage is the message size limit of the protocol.
	maxMessage = 4 << 20
	// Agents ping every 30 s, so the server must accept that rate. It pings
	// itself to notice dead connections.
	minAgentPingInterval = 20 * time.Second
	serverPingAfter      = 30 * time.Second
	serverPingTimeout    = 10 * time.Second
	// handshakeTimeout bounds TLS and HTTP/2 setup of a new connection.
	handshakeTimeout = 20 * time.Second
	// callTimeout bounds the work behind one message or unary call.
	callTimeout         = 10 * time.Second
	defaultHelloTimeout = 10 * time.Second
	maxStreams          = 16

	// Enrolments per client address, from docs/04-api/api-overview.md.
	enrolmentsPerMinute = 10
	// renewalsPerHour bounds what one agent can write by renewing repeatedly.
	renewalsPerHour = 10
)

// Options are the dependencies of a Gateway.
type Options struct {
	Servers *servers.Service
	// Registry must be the one Servers closes streams through.
	Registry *Registry
	// Authority issues the listener certificate and verifies agent certificates.
	Authority *ca.Authority
	// Host is the name or address agents dial, named in the listener
	// certificate.
	Host string
	Log  *slog.Logger
	Now  func() time.Time
	// HelloTimeout bounds the wait for the first message of a stream. Zero
	// means 10 s.
	HelloTimeout time.Duration
	// Work enables jobs, routes and logs. Nil leaves only the connection.
	Work *Work
}

// Gateway serves the enrolment and agent services.
type Gateway struct {
	servers      *servers.Service
	registry     *Registry
	authority    *ca.Authority
	host         string
	log          *slog.Logger
	now          func() time.Time
	helloTimeout time.Duration
	enrolments   *ratelimit.Limiter
	renewals     *ratelimit.Limiter
	server       *grpc.Server
	work         *Work
	// receivers are the goroutines reading agent streams.
	receivers sync.WaitGroup

	mu   sync.Mutex
	cert *tls.Certificate
}

// New prepares a gateway and issues its listener certificate.
func New(o Options) (*Gateway, error) {
	if o.Servers == nil || o.Registry == nil || o.Authority == nil || o.Host == "" || o.Log == nil || o.Now == nil {
		return nil, errors.New("gateway: servers, registry, authority, host, log and clock are required")
	}
	if o.HelloTimeout <= 0 {
		o.HelloTimeout = defaultHelloTimeout
	}
	g := &Gateway{
		servers:      o.Servers,
		registry:     o.Registry,
		authority:    o.Authority,
		host:         o.Host,
		log:          o.Log,
		now:          o.Now,
		work:         o.Work,
		helloTimeout: o.HelloTimeout,
		enrolments:   ratelimit.New(enrolmentsPerMinute, time.Minute, o.Now),
		renewals:     ratelimit.New(renewalsPerHour, time.Hour, o.Now),
	}
	if _, err := g.certificate(nil); err != nil {
		return nil, fmt.Errorf("issue gateway certificate: %w", err)
	}
	g.server = grpc.NewServer(
		grpc.Creds(credentials.NewTLS(g.tlsConfig())),
		grpc.ChainUnaryInterceptor(g.unaryInterceptor),
		grpc.ChainStreamInterceptor(g.streamInterceptor),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: minAgentPingInterval, PermitWithoutStream: true}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: serverPingAfter, Timeout: serverPingTimeout}),
		grpc.MaxRecvMsgSize(maxMessage),
		grpc.MaxSendMsgSize(maxMessage),
		grpc.MaxConcurrentStreams(maxStreams),
		grpc.ConnectionTimeout(handshakeTimeout),
		// Shutdown returns only when no handler is running.
		grpc.WaitForHandlers(true),
	)
	agentv1.RegisterEnrollmentServiceServer(g.server, &enrollmentService{g: g})
	agentv1.RegisterAgentServiceServer(g.server, &agentService{g: g})
	return g, nil
}

// Serve accepts agent connections on listener until Shutdown.
func (g *Gateway) Serve(listener net.Listener) error {
	if err := g.server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve agents: %w", err)
	}
	return nil
}

// Shutdown tells agents to reconnect and stops serving. Calls still running
// when ctx ends are cut off.
func (g *Gateway) Shutdown(ctx context.Context) {
	g.registry.close()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		g.server.GracefulStop()
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		g.server.Stop()
		<-stopped
	}
	g.receivers.Wait()
}

func (g *Gateway) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// Enrolment has no certificate yet. A certificate that is given must
		// verify, and the interceptor demands one for everything else.
		ClientAuth:     tls.VerifyClientCertIfGiven,
		ClientCAs:      g.authority.Pool(),
		GetCertificate: g.certificate,
		// Every connection checks the client certificate afresh.
		SessionTicketsDisabled: true,
		Time:                   g.now,
	}
}

// certificate returns the listener certificate, issuing a new one when a third
// of the lifetime or less remains. The chain holds the CA, which enrolling
// agents check against their pin.
func (g *Gateway) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if g.cert != nil && !pki.NeedsRenewal(g.cert.Leaf, now) {
		return g.cert, nil
	}
	cert, err := g.authority.IssueGateway(g.host)
	if err != nil {
		if g.cert != nil && now.Before(g.cert.Leaf.NotAfter) {
			g.log.Error("renew gateway certificate", slog.Any("error", err))
			return g.cert, nil
		}
		return nil, err
	}
	g.cert = cert
	g.log.Info("gateway certificate issued", slog.Time("not_after", cert.Leaf.NotAfter))
	return cert, nil
}
