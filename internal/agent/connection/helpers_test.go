package connection

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// within bounds every wait, generously, for a loaded test machine.
const within = 10 * time.Second

// fast shrinks the intervals a test waits for.
func fast() Timings {
	return Timings{
		Heartbeat:  50 * time.Millisecond,
		BackoffMin: 10 * time.Millisecond,
		BackoffMax: 100 * time.Millisecond,
		Handshake:  5 * time.Second,
		RenewCheck: time.Hour,
	}
}

func enrollOptions(cp *agenttest.ControlPlane, serverID string) EnrollOptions {
	return EnrollOptions{
		Server: cp.Addr,
		CAPin:  cp.Pin,
		Token:  secret.New(cp.AddToken(serverID)),
		Info:   &agentv1.AgentInfo{Hostname: "test-host", CpuCount: 4},
	}
}

// enrolled enrolls serverID and saves the identity in a new store.
func enrolled(t *testing.T, cp *agenttest.ControlPlane, serverID string) (Store, *Identity) {
	t.Helper()
	id, err := Enroll(t.Context(), enrollOptions(cp, serverID))
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	if err := store.Save(id); err != nil {
		t.Fatal(err)
	}
	return store, id
}

// identityValid is an identity whose certificate is valid from notBefore to
// notAfter, which enrolment would not accept if it had already expired.
func identityValid(t *testing.T, cp *agenttest.ControlPlane, serverID string, notBefore, notAfter time.Time) (Store, *Identity) {
	t.Helper()
	key, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cp.Issue(t, &key.PublicKey, serverID, notBefore, notAfter))
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{ServerID: serverID, Key: key, Certificate: leaf, Authorities: []*x509.Certificate{cp.CA()}}
	store := NewStore(t.TempDir())
	if err := store.Save(id); err != nil {
		t.Fatal(err)
	}
	return store, id
}

type journal struct {
	mu        sync.Mutex
	inventory []*agentv1.JobState
	results   []*agentv1.JobResult
	acked     chan string
}

func newJournal() *journal { return &journal{acked: make(chan string, 16)} }

func (j *journal) Inventory() ([]*agentv1.JobState, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.inventory, nil
}

func (j *journal) UnackedResults() ([]*agentv1.JobResult, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.results, nil
}

func (j *journal) Ack(id string) error {
	j.acked <- id
	return nil
}

type sampler struct{ err error }

func (s sampler) Sample() (*agentv1.HostMetrics, error) {
	return &agentv1.HostMetrics{
		CpuPercent:       12.5,
		MemoryUsedBytes:  1 << 30,
		MemoryTotalBytes: 4 << 30,
		DiskUsedBytes:    10 << 30,
		DiskTotalBytes:   80 << 30,
	}, s.err
}

type docker struct{ err error }

func (d docker) Ping(context.Context) error { return d.err }

func (d docker) ServerVersion(context.Context) (string, error) { return "29.1.0", d.err }

// states records state changes.
type states struct {
	mu   sync.Mutex
	list []State
}

func (s *states) add(state State, _ string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, state)
}

func (s *states) all() []State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]State(nil), s.list...)
}

type agent struct {
	cancel context.CancelFunc
	done   chan error
	states *states
}

// run starts a client with test defaults for anything left unset.
func run(t *testing.T, o Options) *agent {
	t.Helper()
	if o.Journal == nil {
		o.Journal = newJournal()
	}
	if o.Sampler == nil {
		o.Sampler = sampler{}
	}
	if o.Timings == (Timings{}) {
		o.Timings = fast()
	}
	a := &agent{done: make(chan error, 1), states: &states{}}
	o.OnState = a.states.add
	client, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	go func() { a.done <- client.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-a.done:
			a.done <- err
		case <-time.After(within):
			t.Error("Run did not return after cancel")
		}
	})
	return a
}

// wait returns what Run returned.
func (a *agent) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-a.done:
		a.done <- err
		return err
	case <-time.After(within):
		t.Fatal("Run did not return")
		return nil
	}
}

// running fails the test if Run returns within d.
func (a *agent) running(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case err := <-a.done:
		a.done <- err
		t.Fatalf("Run returned %v", err)
	case <-time.After(d):
	}
}

// next returns the agent's next message that is not a heartbeat.
func next(t *testing.T, s *agenttest.Session) *agentv1.AgentMessage {
	t.Helper()
	for {
		msg := receive(t, s)
		if msg.GetHeartbeat() == nil {
			return msg
		}
	}
}

func receive(t *testing.T, s *agenttest.Session) *agentv1.AgentMessage {
	t.Helper()
	select {
	case msg, ok := <-s.Messages:
		if !ok {
			t.Fatal("the stream ended")
		}
		return msg
	case <-time.After(within):
		t.Fatal("no message from the agent")
		return nil
	}
}

func closed(t *testing.T, s *agenttest.Session) error {
	t.Helper()
	select {
	case <-s.Done():
		return s.Err()
	case <-time.After(within):
		t.Fatal("the stream did not end")
		return errors.New("unreachable")
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// skewedClock runs ahead of the real clock by a settable amount.
type skewedClock struct{ ahead atomic.Int64 }

func (c *skewedClock) set(d time.Duration) { c.ahead.Store(int64(d)) }

func (c *skewedClock) now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }
