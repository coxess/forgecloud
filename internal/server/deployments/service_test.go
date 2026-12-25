package deployments_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/jobs/jobstest"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

type apps struct{ app applications.Application }

func (a apps) Settings(context.Context, uuid.UUID) (applications.Application, error) {
	return a.app, nil
}

func (a apps) Env(context.Context, uuid.UUID) ([]applications.Variable, error) {
	return []applications.Variable{{Key: "TOKEN", Value: secret.New("env-secret")}}, nil
}

func (a apps) GitAuth(context.Context, uuid.UUID) (*applications.GitAuth, error) {
	return &applications.GitAuth{Host: "git.example.com", Username: "u", Token: secret.New("git-secret")}, nil
}

type agents struct{ cancelled []uuid.UUID }

func (*agents) Wake(uuid.UUID)          {}
func (a *agents) Cancel(_, j uuid.UUID) { a.cancelled = append(a.cancelled, j) }

type env struct {
	t      *testing.T
	now    time.Time
	store  *jobstest.Store
	s      *deployments.Service
	d      *jobs.Dispatcher
	agents *agents
	dev    authz.Principal
	app    uuid.UUID
	server uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), store: jobstest.New(), agents: &agents{},
		dev: authz.Principal{UserID: uuid.New(), InstanceRole: authz.Member}, app: uuid.New(), server: uuid.New()}
	ring, err := secrets.ParseKeyring(secret.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	project := uuid.New()
	e.store.Apps[e.app] = jobs.App{ProjectID: project, ServerID: e.server}
	e.store.Roles[[2]uuid.UUID{project, e.dev.UserID}] = "developer"
	source := apps{applications.Application{ID: e.app, ProjectID: project, Slug: "web", GitURL: "https://git.example.com/a.git",
		GitBranch: "main", ContainerPort: 3000, ConfigVersion: 1}}
	box := secrets.NewBox(ring)
	log := slog.New(slog.DiscardHandler)
	recorder := audit.NewRecorder(&servertest.AuditLog{}, log)
	clock := func() time.Time { return e.now }
	e.s = deployments.NewService(e.store, e.store, source, e.agents, box, recorder, log, clock)
	e.d = jobs.NewDispatcher(e.store, source, box, recorder, log, clock, nil)
	return e
}

func (e *env) create(kind string, key string) deployments.View {
	e.t.Helper()
	v, err := e.s.Create(e.t.Context(), e.dev, e.app, deployments.Request{Type: kind, Key: key})
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) offer() *agentv1.JobOffer {
	e.t.Helper()
	offers, err := e.d.Offers(e.t.Context(), e.server)
	if err != nil || len(offers) != 1 {
		e.t.Fatalf("offers: %v %v", offers, err)
	}
	return offers[0]
}

func (e *env) get(id uuid.UUID) deployments.View {
	e.t.Helper()
	v, err := e.s.Get(e.t.Context(), e.dev, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) succeed(job string) {
	e.t.Helper()
	e.must(e.d.Result(e.t.Context(), e.server, &agentv1.JobResult{
		JobId: job, Outcome: agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED, ImageId: "sha256:abc", CommitSha: "abc",
	}))
}

func TestDeploymentRunsAndRollsBack(t *testing.T) {
	e := newEnv(t)
	first := e.create("build", "k1")
	if again := e.create("build", "k1"); again.ID != first.ID {
		t.Fatal("the key did not return the first answer")
	}
	if _, err := e.s.Create(t.Context(), e.dev, e.app, deployments.Request{Type: "redeploy", Key: "k1"}); !apperr.Is(err, apperr.IdempotencyMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := e.s.Create(t.Context(), e.dev, e.app, deployments.Request{Type: "build"}); !apperr.Is(err, apperr.OperationInProgress) {
		t.Fatalf("second: %v", err)
	}
	offer := e.offer()
	spec := offer.GetDeploy()
	if spec.GetSource().GetToken() != "git-secret" || spec.GetRuntime().GetEnv()[0].GetValue() != "env-secret" {
		t.Fatal("the offer lacks its secrets")
	}
	record, err := e.store.Job(t.Context(), uuid.MustParse(offer.GetJobId()))
	e.must(err)
	stored, err := json.Marshal(record)
	e.must(err)
	if strings.Contains(string(stored), "secret") || bytes.Contains(record.Deployment.EnvEnc, []byte("env-secret")) {
		t.Fatal("a secret was stored in the clear")
	}

	// Another server must not speak for this job.
	e.must(e.d.Accepted(t.Context(), uuid.New(), offer.GetJobId()))
	if e.get(first.ID).Status != jobs.Queued {
		t.Fatal("foreign accept applied")
	}
	e.must(e.d.Accepted(t.Context(), e.server, offer.GetJobId()))
	for _, phase := range []agentv1.DeploymentPhase{agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING, agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING} {
		e.must(e.d.Progress(t.Context(), e.server, &agentv1.JobProgress{JobId: offer.GetJobId(), Phase: phase}))
	}
	if got := e.get(first.ID).Status; got != jobs.Starting {
		t.Fatalf("status %s", got)
	}
	e.succeed(offer.GetJobId())
	if v := e.get(first.ID); v.Status != "succeeded" || !v.CanRollBackTo {
		t.Fatalf("after result: %+v", v)
	}

	back, err := e.s.Create(t.Context(), e.dev, e.app, deployments.Request{Type: "rollback", Source: &first.ID})
	e.must(err)
	if spec := e.offer().GetDeploy(); spec.GetImageId() != "sha256:abc" || spec.GetRuntime().GetEnv()[0].GetValue() != "env-secret" || spec.GetSource() != nil {
		t.Fatalf("rollback spec: %v", spec.GetImageId())
	}
	if back.Number != 2 {
		t.Fatalf("number %d", back.Number)
	}
}

func TestCancel(t *testing.T) {
	e := newEnv(t)
	v := e.create("build", "")
	if _, done, err := e.s.Cancel(t.Context(), e.dev, v.ID); err != nil || !done {
		t.Fatalf("before dispatch: %v %v", done, err)
	}
	v = e.create("build", "")
	job := e.offer().GetJobId()
	if _, done, err := e.s.Cancel(t.Context(), e.dev, v.ID); err != nil || done || len(e.agents.cancelled) != 1 {
		t.Fatalf("after dispatch: %v %v", done, err)
	}
	e.must(e.d.Progress(t.Context(), e.server, &agentv1.JobProgress{JobId: job, Phase: agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING}))
	if _, _, err := e.s.Cancel(t.Context(), e.dev, v.ID); !apperr.Is(err, apperr.NotCancellable) {
		t.Fatalf("routing: %v", err)
	}
}

func TestOffersAndReconciliation(t *testing.T) {
	e := newEnv(t)
	v := e.create("build", "")
	for range jobs.MaxOffers {
		e.offer()
		if offers, _ := e.d.Offers(t.Context(), e.server); len(offers) != 0 {
			t.Fatal("offered again too early")
		}
		e.now = e.now.Add(jobs.ReofferAfter)
	}
	_, err := e.d.Offers(t.Context(), e.server)
	e.must(err)
	if got := e.get(v.ID); got.Status != "failed" || got.ErrorCode != jobs.CodeLost {
		t.Fatalf("exhausted: %+v", got)
	}

	// Unaccepted jobs are offered again, running unknown ones are lost.
	v = e.create("build", "")
	job := e.offer().GetJobId()
	_, err = e.d.Reconcile(t.Context(), e.server, &agentv1.Hello{})
	e.must(err)
	e.offer()
	e.must(e.d.Accepted(t.Context(), e.server, job))
	_, err = e.d.Reconcile(t.Context(), e.server, &agentv1.Hello{})
	e.must(err)
	if got := e.get(v.ID); got.ErrorCode != jobs.CodeLost {
		t.Fatalf("lost: %+v", got)
	}

	// A late success corrects what is active, the job stays failed.
	e.succeed(job)
	if got := e.get(v.ID); got.Status != "failed" {
		t.Fatalf("late: %+v", got)
	}
	app, err := e.store.App(t.Context(), e.app)
	e.must(err)
	if app.ActiveDeploymentID.UUID != v.ID {
		t.Fatal("active deployment not corrected")
	}
}

func TestDeadlineAndRemoval(t *testing.T) {
	e := newEnv(t)
	v := e.create("build", "")
	e.now = e.now.Add(jobs.DeployQueueDeadline)
	_, err := e.d.Sweep(t.Context())
	e.must(err)
	if got := e.get(v.ID); got.ErrorCode != jobs.CodeDeadline {
		t.Fatalf("deadline: %+v", got)
	}
	volume := uuid.New()
	e.must(e.s.Removed(t.Context(), applications.Removal{ApplicationID: e.app, ServerID: e.server, DeleteVolumes: true, VolumeIDs: []uuid.UUID{volume}}))
	spec := e.offer().GetRemoveApplication()
	if !spec.GetDeleteVolumes() || spec.GetVolumeIds()[0] != volume.String() {
		t.Fatalf("removal: %v", spec)
	}
}

func TestOutsidersSeeNothing(t *testing.T) {
	e := newEnv(t)
	v := e.create("build", "")
	other := authz.Principal{UserID: uuid.New(), InstanceRole: authz.Member}
	if _, err := e.s.Get(t.Context(), other, v.ID); !apperr.Is(err, apperr.NotFound) {
		t.Fatalf("get: %v", err)
	}
	if _, err := e.s.Logs(t.Context(), other, v.ID, 0, 10); !apperr.Is(err, apperr.NotFound) {
		t.Fatalf("logs: %v", err)
	}
}

func (e *env) state(status string) {
	app := e.store.Apps[e.app]
	app.ObservedStatus = status
	e.store.Apps[e.app] = app
}

func (e *env) status() string {
	e.t.Helper()
	app, err := e.store.App(e.t.Context(), e.app)
	e.must(err)
	return app.ObservedStatus
}

func TestLifecycleAndVolumes(t *testing.T) {
	e := newEnv(t)
	e.state(jobs.StatusNotDeployed)
	if err := e.s.Act(t.Context(), e.dev, e.app, jobs.Stop); !apperr.Is(err, apperr.NoActiveDeployment) {
		t.Fatalf("stop without container: %v", err)
	}
	for _, bad := range []string{"/", "/etc", "/proc/1", "data", "/a/../b", "/a:ro", "/dev/"} {
		if _, err := e.s.CreateVolume(t.Context(), e.dev, e.app, "data", bad); !apperr.Is(err, apperr.ValidationFailed) {
			t.Errorf("path %q: %v", bad, err)
		}
	}
	volume, err := e.s.CreateVolume(t.Context(), e.dev, e.app, "data", "/var/data")
	e.must(err)
	if _, err := e.s.CreateVolume(t.Context(), e.dev, e.app, "data", "/other"); !apperr.Is(err, apperr.AlreadyExists) {
		t.Fatalf("same name: %v", err)
	}

	e.create("build", "")
	offer := e.offer()
	if got := offer.GetDeploy().GetRuntime().GetVolumes(); len(got) != 1 || got[0].GetMountPath() != "/var/data" {
		t.Fatalf("mounts: %v", got)
	}
	e.succeed(offer.GetJobId())

	// Only an owner deletes, and only while stopped.
	if _, err := e.s.DeleteVolume(t.Context(), e.dev, volume.ID); !apperr.Is(err, apperr.Forbidden) {
		t.Fatalf("developer: %v", err)
	}
	e.store.Roles[[2]uuid.UUID{e.store.Apps[e.app].ProjectID, e.dev.UserID}] = "owner"
	if _, err := e.s.DeleteVolume(t.Context(), e.dev, volume.ID); !apperr.Is(err, apperr.ResourceInUse) {
		t.Fatalf("running: %v", err)
	}

	e.must(e.s.Act(t.Context(), e.dev, e.app, jobs.Stop))
	if err := e.s.Act(t.Context(), e.dev, e.app, jobs.Start); !apperr.Is(err, apperr.OperationInProgress) {
		t.Fatalf("second action: %v", err)
	}
	stop := e.offer()
	if stop.GetStop().GetApplicationId() != e.app.String() {
		t.Fatalf("offer: %v", stop)
	}
	e.succeed(stop.GetJobId())
	if e.status() != jobs.StatusStopped {
		t.Fatalf("status %s", e.status())
	}
	last, err := e.s.LastAction(t.Context(), e.app)
	e.must(err)
	if last.Type != jobs.Stop || last.Status != jobs.Succeeded {
		t.Fatalf("last action: %+v", last)
	}

	_, err = e.s.DeleteVolume(t.Context(), e.dev, volume.ID)
	e.must(err)
	remove := e.offer()
	if remove.GetRemoveVolume().GetVolumeId() != volume.ID.String() {
		t.Fatalf("offer: %v", remove)
	}
	e.succeed(remove.GetJobId())
	if left, _ := e.store.Volumes(t.Context(), e.app); len(left) != 0 || e.status() != jobs.StatusNotDeployed {
		t.Fatalf("after removal: %v %s", left, e.status())
	}
	// Redeploy starts it again without the volume.
	e.create("redeploy", "")
	if got := e.offer().GetDeploy().GetRuntime().GetVolumes(); len(got) != 0 {
		t.Fatalf("mounts: %v", got)
	}
}

func TestExpiredRunningJobIsCancelledAndMissingImageReleased(t *testing.T) {
	e := newEnv(t)
	first := e.create("build", "")
	e.succeed(e.offer().GetJobId())

	e.create("redeploy", "")
	job := e.offer().GetJobId()
	e.must(e.d.Result(t.Context(), e.server, &agentv1.JobResult{
		JobId: job, Outcome: agentv1.JobOutcome_JOB_OUTCOME_FAILED, ErrorCode: jobs.CodeNoImage,
	}))
	if e.get(first.ID).CanRollBackTo {
		t.Fatal("the missing image is still offered")
	}

	e.create("build", "")
	job = e.offer().GetJobId()
	e.must(e.d.Accepted(t.Context(), e.server, job))
	e.now = e.now.Add(jobs.DeployRunDeadline)
	swept, err := e.d.Sweep(t.Context())
	e.must(err)
	if len(swept.Cancel) != 1 || swept.Cancel[0].ID.String() != job {
		t.Fatalf("swept: %+v", swept)
	}
	reconciled, err := e.d.Reconcile(t.Context(), e.server, &agentv1.Hello{Jobs: []*agentv1.JobState{{JobId: job}}})
	e.must(err)
	if len(reconciled.Cancel) != 1 {
		t.Fatalf("reconcile: %+v", reconciled)
	}
}
