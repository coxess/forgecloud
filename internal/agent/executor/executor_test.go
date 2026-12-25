package executor

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/coxess/forgecloud/internal/agent/build"
	"github.com/coxess/forgecloud/internal/agent/jobs"
	"github.com/coxess/forgecloud/internal/agent/logship"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/agent/runtime"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

type fakeRuntime struct {
	Runtime
	deploys  atomic.Int32
	switched bool
	// routing, when set, holds a deployment before its commit point.
	routing chan struct{}
	// failRecover is how many calls of Recover fail.
	failRecover atomic.Int32
	recovers    atomic.Int32
}

func (*fakeRuntime) Check(*agentv1.DeploySpec) error { return nil }

func (f *fakeRuntime) Deploy(ctx context.Context, _ *agentv1.DeploySpec, _ string, r runtime.Reporter) ([]string, error) {
	f.deploys.Add(1)
	if err := r.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING); err != nil {
		return nil, err
	}
	if f.routing != nil {
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-f.routing:
		}
	}
	return nil, r.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING)
}

func (f *fakeRuntime) Recover(context.Context, string, string) (bool, []string, error) {
	f.recovers.Add(1)
	if f.failRecover.Add(-1) >= 0 {
		return false, nil, errors.New("docker is not there")
	}
	return f.switched, nil, nil
}
func (*fakeRuntime) Tail(context.Context, string, int, io.Writer, io.Writer) error { return nil }

type fakeBuilder struct {
	build.Builder
	err error
}

func (b fakeBuilder) Build(_ context.Context, r build.Request) (build.Result, error) {
	r.OnCommit("abc")
	return build.Result{ImageID: "sha256:new", CommitSHA: "abc"}, b.err
}

func newExecutor(t *testing.T, rt *fakeRuntime, b build.Builder) (*Executor, *jobs.Journal) {
	t.Helper()
	journal, err := jobs.Open(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := New(Options{Journal: journal, Runtime: rt, Builder: b, Logs: logship.New(t.TempDir(), nil), Policy: policy.Default(), LogFlush: time.Millisecond})
	t.Cleanup(e.Close)
	return e, journal
}

func offer(id string, kind agentv1.DeploymentType) *agentv1.JobOffer {
	return &agentv1.JobOffer{JobId: id, ServerId: "s", Spec: &agentv1.JobOffer_Deploy{Deploy: &agentv1.DeploySpec{
		DeploymentId: "d", ApplicationId: "a", Type: kind, ImageId: "sha256:old",
		Source: &agentv1.GitSource{Url: "https://git.example.com/r", Token: "s3cr3t-token"},
	}}}
}

const (
	redeploy = agentv1.DeploymentType_DEPLOYMENT_TYPE_REDEPLOY
	building = agentv1.DeploymentType_DEPLOYMENT_TYPE_BUILD
)

// result reads the outbox up to the next result.
func result(t *testing.T, e *Executor) *agentv1.JobResult {
	t.Helper()
	for {
		select {
		case msg := <-e.Outbox():
			if r := msg.GetJobResult(); r != nil {
				return r
			}
			if r := msg.GetJobRejected(); r != nil {
				t.Fatal("rejected", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no result")
		}
	}
}

func TestDuplicateRunsOnce(t *testing.T) {
	rt := &fakeRuntime{}
	e, _ := newExecutor(t, rt, nil)
	e.Offer(offer("j1", redeploy), "s")
	first := result(t, e)
	e.Offer(offer("j1", redeploy), "s")
	again := result(t, e)
	if rt.deploys.Load() != 1 || first.Outcome != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED || again.GetImageId() != "sha256:old" {
		t.Error(rt.deploys.Load(), first, again)
	}
}

func TestCancel(t *testing.T) {
	rt := &fakeRuntime{routing: make(chan struct{})}
	e, _ := newExecutor(t, rt, nil)
	e.Offer(offer("j1", redeploy), "s")
	e.Cancel("j1")
	if got := result(t, e); got.Outcome != agentv1.JobOutcome_JOB_OUTCOME_CANCELLED {
		t.Error(got)
	}
}

func TestBuildFailureDeploysNothing(t *testing.T) {
	rt := &fakeRuntime{}
	e, _ := newExecutor(t, rt, fakeBuilder{err: &build.Error{Code: build.CodeBuildFailed, Message: "step s3cr3t-token failed"}})
	e.Offer(offer("j1", building), "s")
	got := result(t, e)
	if rt.deploys.Load() != 0 || got.ErrorCode != "build_failed" || got.CommitSha != "abc" || strings.Contains(got.ErrorMessage, "s3cr3t") {
		t.Error(got)
	}
}

func TestRejects(t *testing.T) {
	e, _ := newExecutor(t, &fakeRuntime{}, nil)
	insecure := offer("j2", building)
	insecure.GetDeploy().Source.Url = "http://git.example.com/r"
	e.Offer(offer("j1", redeploy), "other")
	e.Offer(insecure, "s")
	for range 2 {
		if msg := <-e.Outbox(); msg.GetJobRejected().GetCode() != "policy_violation" {
			t.Error(msg)
		}
	}
}

func TestRestartRecovery(t *testing.T) {
	for _, switched := range []bool{false, true} {
		rt := &fakeRuntime{routing: make(chan struct{}), switched: switched}
		e, journal := newExecutor(t, rt, nil)
		e.Offer(offer("j1", redeploy), "s")
		for entries, _ := journal.Unfinished(); entries[0].Phase != "DEPLOYMENT_PHASE_STARTING"; entries, _ = journal.Unfinished() {
			time.Sleep(time.Millisecond)
		}
		e.Close() // interrupted: no result is recorded
		if left, _ := journal.Unfinished(); len(left) != 1 {
			t.Fatal("the job did not stay unfinished")
		}
		rt.failRecover.Store(2)
		next := New(Options{Journal: journal, Runtime: rt, RecoverRetry: time.Millisecond})
		next.Recover(t.Context())
		got := result(t, next)
		succeeded := got.Outcome == agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED
		if succeeded != switched || (!switched && got.ErrorCode != "agent_interrupted") {
			t.Error(switched, got)
		}
		if rt.recovers.Load() != 3 {
			t.Error("recovery was not tried again", rt.recovers.Load())
		}
		next.Close()
	}
}

// logServer takes log batches and acknowledges them only once released.
type logServer struct {
	agentv1.AgentServiceClient
	grpc.BidiStreamingClient[agentv1.LogBatch, agentv1.LogAck]
	ctx      context.Context
	received chan *agentv1.LogBatch
	release  chan struct{}
	acks     chan *agentv1.LogAck
}

func (s *logServer) UploadLogs(ctx context.Context, _ ...grpc.CallOption) (grpc.BidiStreamingClient[agentv1.LogBatch, agentv1.LogAck], error) {
	s.ctx = ctx
	return s, nil
}

func (s *logServer) Send(b *agentv1.LogBatch) error {
	s.received <- b
	go func() {
		<-s.release
		s.acks <- &agentv1.LogAck{Source: &agentv1.LogAck_JobId{JobId: b.GetJobId()}, Seq: b.FirstSeq + uint64(len(b.Lines)) - 1}
	}()
	return nil
}

func (s *logServer) Recv() (*agentv1.LogAck, error) {
	select {
	case a := <-s.acks:
		return a, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func TestResultFollowsTheLog(t *testing.T) {
	journal, err := jobs.Open(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := New(Options{Journal: journal, Runtime: &fakeRuntime{}, Builder: fakeBuilder{err: errors.New("broken")},
		Logs: logship.New(t.TempDir(), nil), Policy: policy.Default(), LogFlush: time.Minute})
	t.Cleanup(e.Close)
	server := &logServer{received: make(chan *agentv1.LogBatch, 16), release: make(chan struct{}), acks: make(chan *agentv1.LogAck, 16)}
	go e.Session(t.Context(), server)
	e.Offer(offer("j1", building), "s")

	select {
	case <-server.received:
	case <-time.After(5 * time.Second):
		t.Fatal("no log")
	}
	quiet := time.After(300 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case msg := <-e.Outbox():
			if msg.GetJobResult() != nil {
				t.Fatal("the result overtook the log")
			}
		case <-quiet:
			waiting = false
		}
	}
	close(server.release)
	if got := result(t, e); got.Outcome != agentv1.JobOutcome_JOB_OUTCOME_FAILED {
		t.Error(got)
	}
}
