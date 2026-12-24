package connection

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/version"
)

func TestClientProtocol(t *testing.T) {
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	journal := newJournal()
	journal.inventory = []*agentv1.JobState{{JobId: "job-1", Outcome: agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED}}
	journal.results = []*agentv1.JobResult{{JobId: "job-1", Outcome: agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED}}
	a := run(t, Options{
		Server: cp.Addr, Store: store, Journal: journal, Docker: docker{},
		Info: &agentv1.AgentInfo{Hostname: "test-host"},
	})

	session := cp.Accept(t, within)
	if session.ServerID != "srv-1" {
		t.Errorf("server ID %q", session.ServerID)
	}
	hello := session.Hello
	if info := hello.GetInfo(); info.GetHostname() != "test-host" || info.GetDockerVersion() != "29.1.0" ||
		info.GetProtocolMajor() != version.ProtocolMajor {
		t.Errorf("hello info %v", info)
	}
	if len(hello.GetJobs()) != 1 || hello.GetJobs()[0].GetJobId() != "job-1" {
		t.Errorf("hello jobs %v", hello.GetJobs())
	}

	if result := receive(t, session).GetJobResult(); result.GetJobId() != "job-1" {
		t.Fatalf("the first message after Hello is not the unacknowledged result, got %v", result)
	}
	beat := receive(t, session).GetHeartbeat()
	if beat == nil {
		t.Fatal("no heartbeat after the results")
	}
	if beat.GetHost().GetCpuPercent() != 12.5 || !beat.GetDockerAvailable() || beat.GetSampledAt() == nil {
		t.Errorf("heartbeat %v", beat)
	}
	start := time.Now()
	for range 3 {
		if receive(t, session).GetHeartbeat() == nil {
			t.Fatal("expected a heartbeat")
		}
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("3 heartbeats in %v with a 50 ms interval", d)
	}

	session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_ResultAck{ResultAck: &agentv1.ResultAck{JobId: "job-1"}}})
	select {
	case id := <-journal.acked:
		if id != "job-1" {
			t.Errorf("acknowledged %q", id)
		}
	case <-time.After(within):
		t.Fatal("the acknowledgement was not recorded")
	}

	offers := []*agentv1.JobOffer{
		{JobId: "job-2", ServerId: "srv-1", Spec: &agentv1.JobOffer_Deploy{Deploy: &agentv1.DeploySpec{}}},
		{JobId: "job-3", ServerId: "srv-1", Spec: &agentv1.JobOffer_Restart{Restart: &agentv1.RestartSpec{}}},
		{JobId: "job-4", ServerId: "another-server"},
	}
	for _, offer := range offers {
		session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_JobOffer{JobOffer: offer}})
		rejected := next(t, session).GetJobRejected()
		if rejected.GetJobId() != offer.GetJobId() || rejected.GetCode() != "unsupported_job" || rejected.GetMessage() == "" {
			t.Errorf("offer %s: got %v", offer.GetJobId(), rejected)
		}
	}

	for generation, routes := range map[uint64][]*agentv1.Route{1: nil, 2: {{Hostname: "app.example.com"}}} {
		session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_RouteSnapshot{
			RouteSnapshot: &agentv1.RouteSnapshot{Generation: generation, Routes: routes},
		}})
		applied := next(t, session).GetRoutesApplied()
		if applied.GetGeneration() != generation || (applied.GetError() == "") != (len(routes) == 0) {
			t.Errorf("snapshot %d with %d routes: got %v", generation, len(routes), applied)
		}
	}

	// Messages this version does not act on leave the stream running.
	session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_CancelJob{CancelJob: &agentv1.CancelJob{JobId: "job-9"}}})
	session.Send(&agentv1.ControlMessage{})
	if receive(t, session).GetHeartbeat() == nil {
		t.Error("expected a heartbeat")
	}

	a.cancel()
	if err := a.wait(t); err != nil {
		t.Errorf("Run = %v", err)
	}
	if err := closed(t, session); err != nil {
		t.Errorf("the stream did not close cleanly: %v", err)
	}
	want := []State{StateConnecting, StateConnected, StateStopped}
	if got := a.states.all(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("states %v, want %v", got, want)
	}
}

func TestClientReportsUnavailableDocker(t *testing.T) {
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	run(t, Options{Server: cp.Addr, Store: store, Docker: docker{err: errors.New("no socket")}, Sampler: sampler{err: errors.New("no /proc")}})

	session := cp.Accept(t, within)
	if v := session.Hello.GetInfo().GetDockerVersion(); v != "" {
		t.Errorf("docker version %q", v)
	}
	beat := receive(t, session).GetHeartbeat()
	if beat.GetDockerAvailable() || beat.GetHost().GetMemoryTotalBytes() == 0 {
		t.Errorf("heartbeat %v", beat)
	}
}

func TestClientReconnects(t *testing.T) {
	cp := agenttest.New(t)
	store, id := enrolled(t, cp, "srv-1")
	proxy := agenttest.NewProxy(t, cp.Addr)
	a := run(t, Options{Server: proxy.Addr, Store: store})
	session := cp.Accept(t, within)

	faults := []struct {
		name   string
		inject func(s *agenttest.Session)
	}{
		{"clean close", func(s *agenttest.Session) { s.End(nil) }},
		{"stream replaced", func(s *agenttest.Session) { s.End(status.Error(codes.Aborted, "replaced")) }},
		{"server unavailable", func(s *agenttest.Session) { s.End(status.Error(codes.Unavailable, "database down")) }},
		{"planned restart", func(s *agenttest.Session) {
			s.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_Reconnect{Reconnect: &agentv1.Reconnect{}}})
		}},
		{"connection reset", func(*agenttest.Session) { proxy.Reset() }},
		{"connection closed", func(*agenttest.Session) { proxy.Close() }},
	}
	for _, f := range faults {
		f.inject(session)
		_ = closed(t, session)
		session = cp.Accept(t, within)
		if session.ServerID != id.ServerID || receive(t, session).GetHeartbeat() == nil {
			t.Fatalf("%s: the new stream is not working", f.name)
		}
	}
	a.running(t, 0)

	cp.Stop()
	_ = closed(t, session)
	time.Sleep(300 * time.Millisecond) // several failed attempts
	cp.Restart(t)
	cp.Accept(t, within)
	a.running(t, 0)
}

func TestClientStopsWhenRevoked(t *testing.T) {
	t.Run("stream closed by revocation", func(t *testing.T) {
		cp := agenttest.New(t)
		store, _ := enrolled(t, cp, "srv-1")
		a := run(t, Options{Server: cp.Addr, Store: store})
		session := cp.Accept(t, within)

		cp.Revoke("srv-1")
		session.End(status.Error(codes.Unauthenticated, "server revoked"))
		if err := a.wait(t); !errors.Is(err, ErrEnrolmentRequired) {
			t.Fatalf("Run = %v", err)
		}
		if states := a.states.all(); states[len(states)-1] != StateEnrolmentRequired {
			t.Errorf("states %v", states)
		}
		if n := len(cp.Refusals()); n != 0 {
			t.Errorf("%d attempts after the revocation", n)
		}
	})
	t.Run("revoked while offline", func(t *testing.T) {
		cp := agenttest.New(t)
		store, _ := enrolled(t, cp, "srv-1")
		cp.Revoke("srv-1")
		a := run(t, Options{Server: cp.Addr, Store: store})
		if err := a.wait(t); !errors.Is(err, ErrEnrolmentRequired) {
			t.Fatalf("Run = %v", err)
		}
		time.Sleep(300 * time.Millisecond)
		if got := cp.Refusals(); len(got) != 1 || got[0] != codes.Unauthenticated {
			t.Errorf("refusals %v, want one Unauthenticated", got)
		}
	})
}

func TestClientKeepsTryingAfterRefusals(t *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.Aborted, codes.Internal, codes.FailedPrecondition} {
		t.Run(code.String(), func(t *testing.T) {
			cp := agenttest.New(t)
			store, _ := enrolled(t, cp, "srv-1")
			var calls atomic.Int32
			times := make(chan time.Time, 16)
			cp.ConnectError = func() error {
				times <- time.Now()
				if calls.Add(1) <= 3 {
					return status.Error(code, "not now")
				}
				return nil
			}
			timings := fast()
			timings.BackoffMin, timings.BackoffMax = time.Millisecond, 200*time.Millisecond
			// The highest jitter, so that delays are predictable.
			a := run(t, Options{Server: cp.Addr, Store: store, Timings: timings, Rand: func(n int64) int64 { return n - 1 }})
			cp.Accept(t, within)
			a.running(t, 0)

			if n := calls.Load(); n != 4 {
				t.Fatalf("%d attempts", n)
			}
			first := <-times
			gap := (<-times).Sub(first)
			// An unsupported version is retried at the maximum backoff, anything
			// else starts at the minimum.
			if slow := code == codes.FailedPrecondition; slow != (gap >= 190*time.Millisecond) {
				t.Errorf("first retry after %v", gap)
			}
		})
	}
}

func TestClientNotEnrolled(t *testing.T) {
	cp := agenttest.New(t)
	a := run(t, Options{Server: cp.Addr, Store: NewStore(t.TempDir())})
	if err := a.wait(t); !errors.Is(err, ErrEnrolmentRequired) || !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("Run = %v", err)
	}
	if states := a.states.all(); len(states) != 1 || states[0] != StateEnrolmentRequired {
		t.Errorf("states %v", states)
	}
}

func TestClientExpiredCertificate(t *testing.T) {
	t.Run("refused by the control plane", func(t *testing.T) {
		cp := agenttest.New(t)
		now := time.Now()
		store, _ := identityValid(t, cp, "srv-1", now.Add(-31*24*time.Hour), now.Add(-24*time.Hour))
		a := run(t, Options{Server: cp.Addr, Store: store})
		if err := a.wait(t); !errors.Is(err, ErrEnrolmentRequired) {
			t.Fatalf("Run = %v", err)
		}
	})
	t.Run("control plane unreachable", func(t *testing.T) {
		cp := agenttest.New(t)
		now := time.Now()
		store, _ := identityValid(t, cp, "srv-1", now.Add(-31*24*time.Hour), now.Add(-24*time.Hour))
		// A proxy with nothing behind it counts the attempts it turns away.
		proxy := agenttest.NewProxy(t, unused(t))
		a := run(t, Options{Server: proxy.Addr, Store: store})
		a.running(t, 500*time.Millisecond)
		if n := proxy.Accepted(); n < 2 {
			t.Errorf("%d attempts", n)
		}
	})
	t.Run("refused, but this clock says it is valid", func(t *testing.T) {
		cp := agenttest.New(t)
		now := time.Now()
		store, _ := identityValid(t, cp, "srv-1", now.Add(-31*24*time.Hour), now.Add(-24*time.Hour))
		proxy := agenttest.NewProxy(t, cp.Addr)
		slow := func() time.Time { return time.Now().Add(-48 * time.Hour) }
		a := run(t, Options{Server: proxy.Addr, Store: store, Now: slow})
		a.running(t, 500*time.Millisecond)
		if n := proxy.Accepted(); n < 2 {
			t.Errorf("%d attempts", n)
		}
	})
	t.Run("only this clock says it has expired", func(t *testing.T) {
		cp := agenttest.New(t)
		store, _ := enrolled(t, cp, "srv-1")
		ahead := func() time.Time { return time.Now().Add(40 * 24 * time.Hour) }
		a := run(t, Options{Server: cp.Addr, Store: store, Now: ahead})
		cp.Accept(t, within)
		a.running(t, 300*time.Millisecond)
	})
}

// unused is a loopback address nothing listens on.
func unused(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func TestClientHandshakeTimeout(t *testing.T) {
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	release := make(chan struct{})
	var calls atomic.Int32
	cp.ConnectError = func() error {
		if calls.Add(1) == 1 {
			<-release
		}
		return nil
	}
	t.Cleanup(func() { close(release) })
	timings := fast()
	timings.Handshake = 500 * time.Millisecond
	run(t, Options{Server: cp.Addr, Store: store, Timings: timings})
	// The first stream never gets a Welcome, the second does.
	cp.Accept(t, within)
	if n := calls.Load(); n != 2 {
		t.Errorf("%d attempts", n)
	}
}

func TestClientStopsWhileConnecting(t *testing.T) {
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	cp.ConnectError = func() error {
		entered <- struct{}{}
		<-release
		return nil
	}
	t.Cleanup(func() { close(release) })
	a := run(t, Options{Server: cp.Addr, Store: store})
	select {
	case <-entered:
	case <-time.After(within):
		t.Fatal("no attempt")
	}
	start := time.Now()
	a.cancel()
	if err := a.wait(t); err != nil {
		t.Errorf("Run = %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("stopping took %v", d)
	}
}

func TestClientStopsDuringBackoff(t *testing.T) {
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	timings := fast()
	timings.BackoffMin, timings.BackoffMax = time.Hour, time.Hour
	a := run(t, Options{Server: unused(t), Store: store, Timings: timings, Rand: func(n int64) int64 { return n - 1 }})
	a.running(t, 200*time.Millisecond)
	a.cancel()
	if err := a.wait(t); err != nil {
		t.Errorf("Run = %v", err)
	}
	if states := a.states.all(); states[len(states)-1] != StateStopped {
		t.Errorf("states %v", states)
	}
}

// A half-open connection is only visible to keepalive. gRPC does not ping more
// often than every 10 s, so this is the fastest it can be shown. Production
// timings are measured by spike S-4.
func TestClientDetectsHalfOpenConnection(t *testing.T) {
	if testing.Short() {
		t.Skip("takes at least 10 s")
	}
	cp := agenttest.New(t)
	store, _ := enrolled(t, cp, "srv-1")
	proxy := agenttest.NewProxy(t, cp.Addr)
	timings := fast()
	timings.KeepaliveTime, timings.KeepaliveTimeout = 10*time.Second, time.Second
	run(t, Options{Server: proxy.Addr, Store: store, Timings: timings})
	// A heartbeat shows that the agent has its Welcome.
	receive(t, cp.Accept(t, within))

	proxy.HalfOpen()
	start := time.Now()
	cp.Accept(t, 30*time.Second)
	elapsed := time.Since(start)
	if elapsed < 9*time.Second {
		t.Errorf("reconnected after %v, sooner than keepalive can notice", elapsed)
	}
	t.Logf("reconnected %v after the connection was forgotten", elapsed.Round(100*time.Millisecond))
}

func TestClientRequiresDependencies(t *testing.T) {
	valid := Options{Server: "forge.example.com:7443", Store: NewStore("/nonexistent"), Journal: newJournal(), Sampler: sampler{}}
	if _, err := New(valid); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Options){
		"address": func(o *Options) { o.Server = "forge.example.com" },
		"store":   func(o *Options) { o.Store = Store{} },
		"journal": func(o *Options) { o.Journal = nil },
		"sampler": func(o *Options) { o.Sampler = nil },
	} {
		o := valid
		change(&o)
		if _, err := New(o); err == nil {
			t.Errorf("missing %s accepted", name)
		}
	}
}

func TestClientRunWithBrokenIdentity(t *testing.T) {
	store := NewStore(t.TempDir())
	cp := agenttest.New(t)
	_, id := enrolled(t, cp, "srv-1")
	if err := store.Save(id); err != nil {
		t.Fatal(err)
	}
	// Readable by others, so refused rather than used.
	chmod(t, store.Path(), 0o644)
	client, err := New(Options{Server: cp.Addr, Store: store, Journal: newJournal(), Sampler: sampler{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	if err := client.Run(ctx); err == nil || errors.Is(err, ErrEnrolmentRequired) {
		t.Fatalf("Run = %v", err)
	}
}
