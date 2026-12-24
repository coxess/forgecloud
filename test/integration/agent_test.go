// Package integration runs the real agent connection against the real gateway on
// a loopback port, with in-memory stores in place of PostgreSQL. The agent and
// the server may not import each other, so these tests live here.
package integration

import (
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/agent/connection"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/gateway/gatewaytest"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const (
	within      = 10 * time.Second
	memoryTotal = 4 << 30
	day         = 24 * time.Hour
)

// journal is empty, since jobs arrive in phase 2.
type journal struct{}

func (journal) Inventory() ([]*agentv1.JobState, error)       { return nil, nil }
func (journal) UnackedResults() ([]*agentv1.JobResult, error) { return nil, nil }
func (journal) Ack(string) error                              { return nil }

type sampler struct{}

func (sampler) Sample() (*agentv1.HostMetrics, error) {
	return &agentv1.HostMetrics{CpuPercent: 12.5, MemoryUsedBytes: 1 << 30, MemoryTotalBytes: memoryTotal}, nil
}

func hostInfo() *agentv1.AgentInfo {
	return &agentv1.AgentInfo{Hostname: "vps-1", Os: "Ubuntu 24.04 LTS", Arch: "amd64", CpuCount: 2}
}

func enroll(t *testing.T, g *gatewaytest.Gateway, token secret.String, pin string) (*connection.Identity, error) {
	t.Helper()
	return connection.Enroll(t.Context(), connection.EnrollOptions{
		Server: g.Addr, CAPin: pin, Token: token, Info: hostInfo(), Now: g.Now,
	})
}

func enrollInto(t *testing.T, g *gatewaytest.Gateway, store connection.Store, token secret.String) {
	t.Helper()
	identity, err := enroll(t, g, token, g.Pin)
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	if err := store.Save(identity); err != nil {
		t.Fatalf("save identity: %v", err)
	}
}

// enrolled adds a server and enrols an agent for it, as the installer does.
func enrolled(t *testing.T, g *gatewaytest.Gateway) (uuid.UUID, connection.Store) {
	t.Helper()
	id, token := g.AddServer(t, "vps-1")
	store := connection.NewStore(t.TempDir())
	enrollInto(t, g, store, token)
	return id, store
}

func certificate(t *testing.T, store connection.Store) *x509.Certificate {
	t.Helper()
	identity, err := store.Load()
	if err != nil {
		t.Fatalf("load identity: %v", err)
	}
	return identity.Certificate
}

// agent is a connection.Client running in the background.
type agent struct {
	stop context.CancelFunc
	done chan struct{}
	err  error // set before done is closed

	mu     sync.Mutex
	states []connection.State
}

// run starts an agent that is stopped when the test ends.
func run(t *testing.T, g *gatewaytest.Gateway, store connection.Store) *agent {
	t.Helper()
	a := &agent{done: make(chan struct{})}
	client, err := connection.New(connection.Options{
		Server:  g.Addr,
		Store:   store,
		Journal: journal{},
		Sampler: sampler{},
		Info:    hostInfo(),
		Logger:  slog.New(slog.NewTextHandler(t.Output(), nil)),
		Timings: connection.Timings{
			Heartbeat:  20 * time.Millisecond,
			BackoffMin: 10 * time.Millisecond,
			BackoffMax: 100 * time.Millisecond,
			RenewCheck: 20 * time.Millisecond,
		},
		OnState: func(state connection.State, _ string) {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.states = append(a.states, state)
		},
		Now: g.Now,
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel
	go func() {
		defer close(a.done)
		a.err = client.Run(ctx)
	}()
	t.Cleanup(func() {
		a.stop()
		_ = a.wait(t)
	})
	return a
}

// wait returns what Run returned.
func (a *agent) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-a.done:
		return a.err
	case <-time.After(within):
		t.Fatal("the agent did not stop")
		return nil
	}
}

// entered counts how often the agent changed to state.
func (a *agent) entered(state connection.State) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(a.states), func(s connection.State) bool { return s != state }))
}

func TestAgentConnectsAndReports(t *testing.T) {
	g := gatewaytest.Start(t)
	id, store := enrolled(t, g)
	a := run(t, g, store)

	g.WaitStatus(t, id, servers.Online, within)
	g.Wait(t, within, "the heartbeat metrics are visible", func() bool {
		m := g.View(t, id).Metrics
		return m != nil && m.MemoryTotalBytes == memoryTotal && m.CPUPercent == 12.5
	})
	if g.Server(t, id).AgentVersion == "" {
		t.Error("no agent version was recorded")
	}

	a.stop()
	if err := a.wait(t); err != nil {
		t.Errorf("Run after cancel: %v", err)
	}
	g.Advance(time.Minute)
	g.Sweep(t)
	g.WaitStatus(t, id, servers.Offline, within)
}

func TestEnrollmentChecksPinAndToken(t *testing.T) {
	g := gatewaytest.Start(t)
	_, token := g.AddServer(t, "vps-1")

	// A wrong pin fails the handshake, so the token is never sent.
	if _, err := enroll(t, g, token, "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("enrolled against a CA that does not match the pin")
	}
	if _, err := enroll(t, g, token, g.Pin); err != nil {
		t.Fatalf("the token did not survive the refused handshake: %v", err)
	}
	if _, err := enroll(t, g, token, g.Pin); !errors.Is(err, connection.ErrTokenRefused) {
		t.Errorf("second use of a token: got %v", err)
	}
}

func TestAgentReconnectsAfterControlPlaneRestart(t *testing.T) {
	g := gatewaytest.Start(t)
	id, store := enrolled(t, g)
	a := run(t, g, store)
	g.Wait(t, within, "the agent is connected", func() bool { return a.entered(connection.StateConnected) == 1 })

	g.Stop()
	g.Wait(t, within, "the agent notices", func() bool { return a.entered(connection.StateConnecting) > 1 })
	restarted := g.Now()
	g.Restart(t)
	// The server hears from the agent before the agent reads Welcome, so both
	// sides are waited for.
	g.Wait(t, within, "the agent is connected to the new process", func() bool {
		return a.entered(connection.StateConnected) == 2 && g.Server(t, id).LastSeenAt.After(restarted)
	})
}

func TestRevokedAgentStopsUntilEnrolledAgain(t *testing.T) {
	g := gatewaytest.Start(t)
	id, store := enrolled(t, g)
	a := run(t, g, store)
	g.WaitStatus(t, id, servers.Online, within)

	g.Revoke(t, id)
	if err := a.wait(t); !errors.Is(err, connection.ErrEnrolmentRequired) {
		t.Fatalf("Run after revocation: got %v", err)
	}
	if err := run(t, g, store).wait(t); !errors.Is(err, connection.ErrEnrolmentRequired) {
		t.Fatalf("Run with the revoked identity: got %v", err)
	}

	enrollInto(t, g, store, g.NewToken(t, id))
	run(t, g, store)
	g.WaitStatus(t, id, servers.Online, within)
}

func TestAgentRenewsItsCertificate(t *testing.T) {
	g := gatewaytest.Start(t)
	id, store := enrolled(t, g)
	first := certificate(t, store)
	run(t, g, store)
	g.WaitStatus(t, id, servers.Online, within)

	// Into the last third of the 30 day lifetime.
	g.Advance(21 * day)
	g.Wait(t, within, "the certificate is replaced", func() bool {
		return certificate(t, store).SerialNumber.Cmp(first.SerialNumber) != 0
	})

	// Past the expiry of the first certificate, only the new one gets back in.
	g.Advance(10 * day)
	restarted := g.Now()
	g.Restart(t)
	g.Wait(t, within, "heartbeats reach the new process", func() bool {
		return g.Server(t, id).LastSeenAt.After(restarted)
	})
}
