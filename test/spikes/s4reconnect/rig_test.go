//go:build spike

// Package s4reconnect is spike S-4: how long the agent stream takes to recover
// from network faults with the production timings. The report is
// docs/10-spikes/S-4-grpc-reconnect.md.
package s4reconnect

import (
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	"github.com/coxess/forgecloud/internal/agent/connection"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/gateway/gatewaytest"
	"github.com/coxess/forgecloud/internal/server/servers"
)

// setupLimit bounds the steps that involve no production timer.
const setupLimit = 20 * time.Second

// event is something one side logged, or a state change of the agent.
type event struct {
	at     time.Time
	source string // agent or server
	msg    string
	detail string        // the error or the reason
	retry  time.Duration // the backoff delay, on the agent
}

type timeline struct {
	mu     sync.Mutex
	events []event
}

func (tl *timeline) add(e event) {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	e.at = time.Now()
	tl.events = append(tl.events, e)
}

// since returns the events of one source with msg that happened after t.
func (tl *timeline) since(t time.Time, source string, msgs ...string) []event {
	tl.mu.Lock()
	defer tl.mu.Unlock()
	var out []event
	for _, e := range tl.events {
		if e.source != source || !e.at.After(t) {
			continue
		}
		for _, m := range msgs {
			if e.msg == m {
				out = append(out, e)
			}
		}
	}
	return out
}

// agentLog records what the agent logs.
type agentLog struct {
	slog.Handler
	tl *timeline
}

func (h agentLog) Handle(ctx context.Context, r slog.Record) error {
	e := event{source: "agent", msg: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "error":
			e.detail = a.Value.String()
		case "retry_in":
			e.retry = a.Value.Duration()
		}
		return true
	})
	h.tl.add(e)
	return h.Handler.Handle(ctx, r)
}

// serverLog records what the gateway logs, one record per Write.
type serverLog struct {
	tl  *timeline
	out io.Writer
}

func (w serverLog) Write(p []byte) (int, error) {
	line := strings.TrimSuffix(string(p), "\n")
	if msg := field(line, "msg"); msg != "" {
		w.tl.add(event{source: "server", msg: msg, detail: field(line, "reason")})
	}
	return w.out.Write(p)
}

// field returns the value of key in a line of the slog text format.
func field(line, key string) string {
	_, rest, ok := strings.Cut(line, " "+key+"=")
	if !ok {
		return ""
	}
	if quoted, err := strconv.QuotedPrefix(rest); err == nil {
		value, _ := strconv.Unquote(quoted)
		return value
	}
	value, _, _ := strings.Cut(rest, " ")
	return value
}

// capture hands gatewaytest our log writer in place of the test's.
type capture struct {
	testing.TB
	w io.Writer
}

func (c capture) Output() io.Writer { return c.w }

type journal struct{}

func (journal) Inventory() ([]*agentv1.JobState, error)       { return nil, nil }
func (journal) UnackedResults() ([]*agentv1.JobResult, error) { return nil, nil }
func (journal) Ack(string) error                              { return nil }

type sampler struct{}

func (sampler) Sample() (*agentv1.HostMetrics, error) {
	return &agentv1.HostMetrics{CpuPercent: 12.5, MemoryUsedBytes: 1 << 30, MemoryTotalBytes: 4 << 30}, nil
}

func hostInfo() *agentv1.AgentInfo {
	return &agentv1.AgentInfo{Hostname: "vps-1", Os: "Ubuntu 24.04 LTS", Arch: "amd64", CpuCount: 2}
}

// rig is one agent behind a faulty network in front of one Control Plane.
type rig struct {
	t     *testing.T
	tl    *timeline
	proxy *agenttest.Proxy
	id    uuid.UUID

	mu        sync.Mutex // guards the gateway across a restart
	g         *gatewaytest.Gateway
	down      bool
	nextSweep time.Time
}

// setup is how a run differs from production.
type setup struct {
	// backoffMax replaces the production maximum backoff, to check a tuning.
	backoffMax time.Duration
	// worstDraw makes every backoff delay as long as the jitter allows.
	worstDraw bool
}

// start runs an enrolled agent with the production timings and waits for its
// first heartbeat.
func start(t *testing.T, s setup) *rig {
	t.Helper()
	r := &rig{t: t, tl: &timeline{}}
	r.g = gatewaytest.Start(capture{t, serverLog{r.tl, t.Output()}})
	id, token := r.g.AddServer(t, "vps-1")
	r.id = id
	identity, err := connection.Enroll(t.Context(), connection.EnrollOptions{
		Server: r.g.Addr, CAPin: r.g.Pin, Token: token, Info: hostInfo(), Now: r.g.Now,
	})
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	store := connection.NewStore(t.TempDir())
	if err := store.Save(identity); err != nil {
		t.Fatalf("save identity: %v", err)
	}
	r.proxy = agenttest.NewProxy(t, r.g.Addr)

	timings := connection.DefaultTimings()
	if s.backoffMax > 0 {
		timings.BackoffMax = s.backoffMax
	}
	options := connection.Options{
		Server:  r.proxy.Addr,
		Store:   store,
		Journal: journal{},
		Sampler: sampler{},
		Info:    hostInfo(),
		Logger:  slog.New(agentLog{slog.NewTextHandler(t.Output(), nil), r.tl}),
		Timings: timings,
		OnState: func(state connection.State, _ string) {
			r.tl.add(event{source: "agent", msg: "state " + string(state)})
		},
		Now: r.g.Now,
	}
	if s.worstDraw {
		options.Rand = func(n int64) int64 { return n - 1 }
	}
	client, err := connection.New(options)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- client.Run(ctx) }()
	swept := make(chan struct{})
	go r.sweep(ctx, swept)
	t.Cleanup(func() {
		cancel()
		<-swept
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("agent: %v", err)
			}
		case <-time.After(setupLimit):
			t.Error("the agent did not stop")
		}
	})
	r.wait(setupLimit, "the first heartbeat", func() bool { return !r.lastBeat().IsZero() })
	return r
}

// sweep marks silent servers offline every 15 s, as the server does. The phase
// against a fault is random, as it is in production.
func (r *rig) sweep(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	r.mu.Lock()
	r.nextSweep = time.Now().Add(rand.N(servers.SweepInterval))
	r.mu.Unlock()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		r.mu.Lock()
		if !r.down && !time.Now().Before(r.nextSweep) {
			r.nextSweep = r.nextSweep.Add(servers.SweepInterval)
			if err := r.g.Servers.SweepSilent(ctx); err != nil && ctx.Err() == nil {
				r.t.Errorf("sweep: %v", err)
			}
		}
		r.mu.Unlock()
	}
}

// restart shuts the Control Plane down as a deployment of it does, keeps it
// down for d and starts it again, with its first sweep 15 s later. It returns
// when the new one began to start.
func (r *rig) restart(d time.Duration) time.Time {
	r.mu.Lock()
	r.down = true
	r.mu.Unlock()
	r.g.Stop()
	time.Sleep(d)
	r.mu.Lock()
	defer r.mu.Unlock()
	at := time.Now()
	r.g.Restart(r.t)
	r.down = false
	r.nextSweep = time.Now().Add(servers.SweepInterval)
	return at
}

// lastBeat is when the server received the newest heartbeat.
func (r *rig) lastBeat() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	view, err := r.g.Servers.Get(context.Background(), r.g.Admin, r.id)
	if err != nil {
		r.t.Errorf("read server: %v", err)
		return time.Time{}
	}
	if view.Metrics == nil {
		return time.Time{}
	}
	return view.Metrics.SampledAt
}

func (r *rig) wait(limit time.Duration, what string, done func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	for !done() {
		if time.Now().After(deadline) {
			r.t.Fatalf("not true after %v: %s", limit, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitAge waits until the newest heartbeat is at least age old, which places a
// fault within the heartbeat interval.
func (r *rig) waitAge(age time.Duration) {
	time.Sleep(time.Until(r.lastBeat().Add(age)))
}

// recovered reports when the server first heard from the agent after the
// network was usable again at restored. A stream that had to be replaced counts
// only from the new one.
func (r *rig) recovered(fault, restored time.Time, reconnects bool) (time.Time, bool) {
	left := r.tl.since(fault, "agent", "state connecting")
	if reconnects && len(left) == 0 {
		return time.Time{}, false
	}
	beat := r.lastBeat()
	if len(left) > 0 {
		again := r.tl.since(left[len(left)-1].at, "agent", "state connected")
		if len(again) == 0 || !beat.After(again[0].at) {
			return time.Time{}, false
		}
	}
	return beat, beat.After(restored)
}
