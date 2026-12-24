// Package gatewaytest runs the real agent gateway on a loopback port with the
// in-memory stores of servertest, so that an agent can be tested against the
// Control Plane without a database. Packages under internal/agent may not
// import it, so such tests live in test/integration.
package gatewaytest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/gateway"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/secret"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// shutdownGrace bounds how long Stop waits for agents before cutting them off.
const shutdownGrace = 2 * time.Second

// Gateway is a running gateway and the state behind it.
type Gateway struct {
	// Addr is the gateway as host:port.
	Addr string
	// Pin identifies the CA to an enrolling agent.
	Pin string
	// Admin is an administrator for calls to Servers.
	Admin authz.Principal

	// Store, Audit and Metrics hold the state, which survives Restart.
	Store   *servertest.Servers
	Audit   *servertest.AuditLog
	Metrics *servertest.Metrics
	// Servers and Registry are replaced by Restart, as a new process would.
	Servers  *servers.Service
	Registry *gateway.Registry

	authority *ca.Authority
	log       *slog.Logger

	clock  sync.Mutex
	offset time.Duration

	mu      sync.Mutex
	current *gateway.Gateway
	served  chan error
}

// Start serves a gateway on 127.0.0.1 until the test ends.
func Start(t testing.TB) *Gateway {
	t.Helper()
	log := &servertest.AuditLog{}
	g := &Gateway{
		Admin:   authz.Principal{UserID: uuid.Must(uuid.NewV7()), InstanceRole: authz.Admin},
		Store:   servertest.NewServers(log),
		Audit:   log,
		Metrics: servertest.NewMetrics(),
		log:     slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelInfo})),
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	ring, err := secrets.ParseKeyring(secret.New(base64.StdEncoding.EncodeToString(key)))
	if err != nil {
		t.Fatalf("gatewaytest: %v", err)
	}
	g.authority, err = ca.Create(t.TempDir(), secrets.NewBox(ring), g.Now)
	if err != nil {
		t.Fatalf("gatewaytest: create CA: %v", err)
	}
	g.Pin = g.authority.Pin()
	g.start(t, "127.0.0.1:0")
	t.Cleanup(g.Stop)
	return g
}

// start builds the services over the stores and serves them on address.
func (g *Gateway) start(t testing.TB, address string) {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("gatewaytest: %v", err)
	}
	g.Addr = listener.Addr().String()
	_, port, err := net.SplitHostPort(g.Addr)
	if err != nil {
		t.Fatalf("gatewaytest: %v", err)
	}
	g.Registry = gateway.NewRegistry()
	g.Servers = servers.NewService(g.Store, g.authority, telemetry.NewService(g.Metrics, g.Now),
		audit.NewRecorder(g.Audit, g.log), g.Registry, g.log, g.Now, servers.Config{
			PublicURL: &url.URL{Scheme: "https", Host: "127.0.0.1"},
			AgentPort: port,
			Version:   version.Version,
		})
	current, err := gateway.New(gateway.Options{
		Servers:   g.Servers,
		Registry:  g.Registry,
		Authority: g.authority,
		Host:      "127.0.0.1",
		Log:       g.log,
		Now:       g.Now,
	})
	if err != nil {
		t.Fatalf("gatewaytest: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- current.Serve(listener) }()
	g.mu.Lock()
	g.current, g.served = current, served
	g.mu.Unlock()
}

// Stop shuts the gateway down as a Control Plane restart does: agents are told
// to reconnect and the port is closed.
func (g *Gateway) Stop() {
	g.mu.Lock()
	current, served := g.current, g.served
	g.current, g.served = nil, nil
	g.mu.Unlock()
	if current == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	current.Shutdown(ctx)
	if err := <-served; err != nil {
		g.log.Error("gatewaytest: serve", slog.Any("error", err))
	}
}

// Restart serves the same state on the same address again, after Stop.
func (g *Gateway) Restart(t testing.TB) {
	t.Helper()
	g.Stop()
	g.start(t, g.Addr)
}

// Now is the clock of the Control Plane: the real time, moved by Advance.
func (g *Gateway) Now() time.Time {
	g.clock.Lock()
	defer g.clock.Unlock()
	return time.Now().Add(g.offset)
}

// Advance moves the Control Plane clock forward.
func (g *Gateway) Advance(d time.Duration) {
	g.clock.Lock()
	defer g.clock.Unlock()
	g.offset += d
}

// AddServer registers a server, as the dashboard does, and returns its ID and a
// single use enrolment token.
func (g *Gateway) AddServer(t testing.TB, name string) (uuid.UUID, secret.String) {
	t.Helper()
	address := "203.0.113.10"
	view, install, err := g.Servers.Create(context.Background(), g.Admin, servers.NewServer{Name: name, PublicIPv4: &address})
	if err != nil {
		t.Fatalf("gatewaytest: add server: %v", err)
	}
	return view.ID, install.Token
}

// NewToken replaces the unused enrolment tokens of a server with a new one,
// which also re-enrols a revoked server.
func (g *Gateway) NewToken(t testing.TB, id uuid.UUID) secret.String {
	t.Helper()
	install, err := g.Servers.CreateEnrollment(context.Background(), g.Admin, id)
	if err != nil {
		t.Fatalf("gatewaytest: new token: %v", err)
	}
	return install.Token
}

// Server returns the stored state of a server.
func (g *Gateway) Server(t testing.TB, id uuid.UUID) servers.Server {
	t.Helper()
	server, ok := g.Store.Snapshot(id)
	if !ok {
		t.Fatalf("gatewaytest: no server %s", id)
	}
	return server
}

// View returns a server as the API shows it, with its latest heartbeat metrics.
// LastSeenAt in it moves with every heartbeat.
func (g *Gateway) View(t testing.TB, id uuid.UUID) servers.View {
	t.Helper()
	view, err := g.Servers.Get(context.Background(), g.Admin, id)
	if err != nil {
		t.Fatalf("gatewaytest: read server: %v", err)
	}
	return view
}

// Revoke revokes the identity of a server, as an administrator does.
func (g *Gateway) Revoke(t testing.TB, id uuid.UUID) {
	t.Helper()
	if _, err := g.Servers.Revoke(context.Background(), g.Admin, id); err != nil {
		t.Fatalf("gatewaytest: revoke: %v", err)
	}
}

// Sweep marks silent servers offline, as the server does every 15 s.
func (g *Gateway) Sweep(t testing.TB) {
	t.Helper()
	if err := g.Servers.SweepSilent(context.Background()); err != nil {
		t.Fatalf("gatewaytest: sweep: %v", err)
	}
}

// WaitStatus waits until a server reaches status.
func (g *Gateway) WaitStatus(t testing.TB, id uuid.UUID, status servers.Status, within time.Duration) {
	t.Helper()
	g.Wait(t, within, fmt.Sprintf("server is %s", status), func() bool { return g.Server(t, id).Status == status })
}

// Wait waits until done returns true, and fails the test after within.
func (g *Gateway) Wait(t testing.TB, within time.Duration, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("gatewaytest: not true after %v: %s", within, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
