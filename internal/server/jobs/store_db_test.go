package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/jobs"
)

type fixture struct {
	t                                  *testing.T
	pool                               *pgxpool.Pool
	store                              *jobs.SQLStore
	user, server, project, application uuid.UUID
	now                                time.Time
}

func newID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := dbtest.New(t)
	f := &fixture{t: t, pool: pool, store: jobs.NewSQLStore(pool), user: newID(), server: newID(), project: newID(),
		now: time.Now().UTC().Truncate(time.Microsecond)}
	f.exec("INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'Ada', 'hash', 'admin')", f.user)
	f.exec("INSERT INTO servers (id, name, public_ipv4, status, created_by) VALUES ($1, 'fra-1', '203.0.113.10', 'online', $2)", f.server, f.user)
	f.exec("INSERT INTO projects (id, name, slug, created_by) VALUES ($1, 'Acme', 'acme', $2)", f.project, f.user)
	f.exec("INSERT INTO project_members (project_id, user_id, role) VALUES ($1, $2, 'owner')", f.project, f.user)
	f.exec("INSERT INTO project_servers (project_id, server_id, granted_by) VALUES ($1, $2, $3)", f.project, f.server, f.user)
	f.application = f.newApplication("web")
	return f
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) newApplication(slug string) uuid.UUID {
	f.t.Helper()
	id := newID()
	f.exec(`INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, container_port)
		VALUES ($1, $2, $3, $4, $4, 'https://github.com/a/b', 'main', 80)`, id, f.project, f.server, slug)
	return id
}

func (f *fixture) event() []audit.Event {
	return []audit.Event{audit.New(f.t.Context(), f.now, "test", "test")}
}

func (f *fixture) creation(application uuid.UUID) *jobs.Creation {
	dep := &jobs.Deployment{ID: newID(), ApplicationID: application, Type: jobs.Build, Status: jobs.Queued, GitBranch: "main",
		Settings: jobs.Settings{ProjectID: f.project, Slug: "web"}, EnvEnc: []byte{1}, ConfigVersion: 1, TriggeredBy: f.user, CreatedAt: f.now}
	return &jobs.Creation{
		Job: jobs.Job{ID: newID(), ServerID: f.server, ApplicationID: application, DeploymentID: uuid.NullUUID{UUID: dep.ID, Valid: true},
			Type: jobs.Deploy, Status: jobs.Pending, NotAfter: f.now.Add(time.Hour), RequestedBy: uuid.NullUUID{UUID: f.user, Valid: true}, CreatedAt: f.now},
		Deployment: dep, Events: f.event(), ExpiredBefore: f.now.Add(-24 * time.Hour),
		Answer: func(d jobs.Deployment) ([]byte, error) { return []byte(`{"id":"` + d.ID.String() + `"}`), nil },
	}
}

func (f *fixture) create(application uuid.UUID) *jobs.Creation {
	f.t.Helper()
	c := f.creation(application)
	if err := f.store.Create(f.t.Context(), c); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *fixture) succeed(c *jobs.Creation) {
	f.t.Helper()
	_, err := f.store.Update(f.t.Context(), c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
		jobs.Finish(r, jobs.Succeeded, "", "", f.now)
		r.Deployment.ImageID, r.Deployment.ImageRetained = fmt.Sprintf("img%d", r.Deployment.Number), true
		return jobs.Effects{Activate: true, Events: f.event()}, nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) count(table string) (n int) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestCreateAndRead(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	c := f.create(f.application)
	if c.Deployment.Number != 1 {
		t.Errorf("number %d", c.Deployment.Number)
	}

	r, err := f.store.Job(ctx, c.Job.ID)
	if err != nil || r.Job.Status != jobs.Pending || r.Deployment == nil || r.Deployment.Settings.Slug != "web" ||
		string(r.Job.Params) != "{}" || !r.Job.NotAfter.Equal(c.Job.NotAfter) {
		t.Fatalf("job %+v, %v", r, err)
	}
	if j, err := f.store.DeploymentJob(ctx, c.Deployment.ID); err != nil || j.ID != c.Job.ID {
		t.Fatalf("deployment job %v, %v", j.ID, err)
	}
	for name, list := range map[string]func() ([]jobs.Job, error){
		"server":      func() ([]jobs.Job, error) { return f.store.ServerJobs(ctx, f.server) },
		"application": func() ([]jobs.Job, error) { return f.store.ApplicationJobs(ctx, f.application) },
	} {
		if got, err := list(); err != nil || len(got) != 1 || got[0].ID != c.Job.ID {
			t.Errorf("%s jobs %v, %v", name, got, err)
		}
	}
	if ids, err := f.store.Expired(ctx, f.now); err != nil || len(ids) != 0 {
		t.Errorf("expired early %v, %v", ids, err)
	}
	if ids, err := f.store.Expired(ctx, c.Job.NotAfter); err != nil || len(ids) != 1 {
		t.Errorf("expired %v, %v", ids, err)
	}

	info, err := f.store.Deployment(ctx, c.Deployment.ID)
	if err != nil || info.TriggeredByName != "Ada" || info.ProjectID != f.project || info.ServerID != f.server || !info.ServerOnline {
		t.Fatalf("deployment %+v, %v", info, err)
	}
	app, err := f.store.App(ctx, f.application)
	if err != nil || app.ProjectID != f.project || app.ServerID != f.server || app.ActiveDeploymentID.Valid || !app.ServerOnline {
		t.Errorf("app %+v, %v", app, err)
	}
	if role, err := f.store.Role(ctx, f.project, f.user); err != nil || role != "owner" {
		t.Errorf("role %q, %v", role, err)
	}
	if role, err := f.store.Role(ctx, f.project, newID()); err != nil || role != "" {
		t.Errorf("stranger role %q, %v", role, err)
	}
	volume := newID()
	f.exec("INSERT INTO volumes (id, application_id, name, mount_path) VALUES ($1, $2, 'data', '/data')", volume, f.application)
	if v, err := f.store.Volumes(ctx, f.application); err != nil || len(v) != 1 || v[0].ID != volume || v[0].MountPath != "/data" || v[0].Deleting {
		t.Errorf("volumes %v, %v", v, err)
	}
	if g, err := f.store.RoutesGeneration(ctx, f.server); err != nil || g != 0 {
		t.Errorf("generation %d, %v", g, err)
	}

	for name, err := range map[string]error{
		"job":            second(f.store.Job(ctx, newID())),
		"deployment job": second(f.store.DeploymentJob(ctx, newID())),
		"deployment":     second(f.store.Deployment(ctx, newID())),
		"app":            second(f.store.App(ctx, newID())),
		"generation":     second(f.store.RoutesGeneration(ctx, newID())),
		"update":         second(f.store.Update(ctx, newID(), nil)),
		"create":         f.store.Create(ctx, f.creation(newID())),
		"busy":           nil,
	} {
		if name != "busy" && !errors.Is(err, jobs.ErrNotFound) {
			t.Errorf("unknown %s: %v", name, err)
		}
	}
	if err := f.store.Create(ctx, f.creation(f.application)); !errors.Is(err, jobs.ErrBusy) {
		t.Errorf("second job: %v", err)
	}
	if n := f.count("deployments"); n != 1 {
		t.Errorf("%d deployments after refused creations", n)
	}

	// A removed application only takes jobs that ask for it.
	f.succeed(c)
	f.exec("UPDATE applications SET deleted_at = now() WHERE id = $1", f.application)
	if err := f.store.Create(ctx, f.creation(f.application)); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("removed application: %v", err)
	}
	removal := &jobs.Creation{AnyApplication: true, Job: jobs.Job{ID: newID(), ServerID: f.server, ApplicationID: f.application,
		Type: jobs.RemoveApplication, Params: []byte(`{"delete_volumes":true}`), NotAfter: f.now, CreatedAt: f.now}}
	if err := f.store.Create(ctx, removal); err != nil {
		t.Fatal(err)
	}
	if r, err := f.store.Job(ctx, removal.Job.ID); err != nil || r.Deployment != nil || r.Job.RequestedBy.Valid {
		t.Errorf("removal %+v, %v", r, err)
	}
	if _, err := f.store.Deployment(ctx, c.Deployment.ID); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("deployment of a removed application: %v", err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestUpdate(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	c := f.create(f.application)
	before := f.count("audit_events")
	stop := errors.New("stop")
	if _, err := f.store.Update(ctx, c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
		r.Job.Status = jobs.Failed
		return jobs.Effects{}, stop
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	at := f.now.Add(time.Second)
	if _, err := f.store.Update(ctx, c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
		if r.Job.Status != jobs.Pending {
			t.Errorf("a refused change was stored: %s", r.Job.Status)
		}
		r.Job.Status, r.Job.OfferCount, r.Job.CancelRequestedAt, r.Job.DispatchedAt, r.Job.StartedAt = jobs.Running, 2, &at, &at, &at
		r.Job.NotAfter, r.Job.ErrorCode, r.Job.ErrorMessage = at, "code", "message"
		d := r.Deployment
		d.Status, d.CommitSHA, d.StartedAt, d.ErrorCode, d.ErrorMessage = jobs.Building, "abc", &at, "c", "m"
		d.Settings.FailedPhase = jobs.Building
		return jobs.Effects{Events: f.event()}, nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := f.store.Job(ctx, c.Job.ID)
	if err != nil {
		t.Fatal(err)
	}
	j, d := r.Job, r.Deployment
	if j.Status != jobs.Running || j.OfferCount != 2 || !j.CancelRequestedAt.Equal(at) || !j.DispatchedAt.Equal(at) ||
		!j.StartedAt.Equal(at) || !j.NotAfter.Equal(at) || j.ErrorCode != "code" || j.ErrorMessage != "message" || j.FinishedAt != nil {
		t.Errorf("job %+v", j)
	}
	if d.Status != jobs.Building || d.CommitSHA != "abc" || !d.StartedAt.Equal(at) || d.ErrorCode != "c" || d.Settings.FailedPhase != jobs.Building {
		t.Errorf("deployment %+v", d)
	}
	if n := f.count("audit_events"); n != before+1 {
		t.Errorf("%d audit events, want %d", n, before+1)
	}
}

func TestActivationImagesAndHistory(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	var all []*jobs.Creation
	for range 7 {
		c := f.create(f.application)
		f.succeed(c)
		all = append(all, c)
	}
	list, err := f.store.Deployments(ctx, f.application, uuid.Nil, 3)
	if err != nil || len(list) != 3 || list[0].Number != 7 || list[2].Number != 5 {
		t.Fatalf("first page %v, %v", list, err)
	}
	rest, err := f.store.Deployments(ctx, f.application, list[2].ID, 10)
	if err != nil || len(rest) != 4 || rest[0].Number != 4 {
		t.Fatalf("second page %v, %v", rest, err)
	}
	for _, d := range append(list, rest...) {
		if d.ImageRetained != (d.Number > 2) {
			t.Errorf("deployment %d retained %v", d.Number, d.ImageRetained)
		}
	}

	observed := func(server, deployment uuid.UUID, status, want string) {
		t.Helper()
		if err := f.store.SetObserved(ctx, server, f.application, deployment, status, f.now); err != nil {
			t.Fatal(err)
		}
		if app, err := f.store.App(ctx, f.application); err != nil || app.ObservedStatus != want {
			t.Errorf("observed %q, %v, want %q", app.ObservedStatus, err, want)
		}
	}
	observed(f.server, all[6].Deployment.ID, "crashed", "crashed")
	observed(f.server, all[5].Deployment.ID, "stopped", "crashed")
	observed(newID(), all[6].Deployment.ID, "stopped", "crashed")

	// A late success of an older deployment does not replace a newer one.
	f.succeed(all[0])
	app, err := f.store.App(ctx, f.application)
	if err != nil || app.ActiveDeploymentID.UUID != all[6].Deployment.ID {
		t.Errorf("active %v, %v", app.ActiveDeploymentID, err)
	}
}

func TestIdempotency(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	since := f.now.Add(-24 * time.Hour)
	key := func() *jobs.Idempotency {
		return &jobs.Idempotency{UserID: f.user, Key: "k", RequestHash: []byte{1}}
	}
	if _, err := f.store.Idempotency(ctx, f.user, "k", since); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatal(err)
	}
	c := f.creation(f.application)
	c.Idempotency = key()
	if err := f.store.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	stored, err := f.store.Idempotency(ctx, f.user, "k", since)
	if err != nil || string(stored.RequestHash) != "\x01" || len(stored.Response) == 0 {
		t.Fatalf("stored %+v, %v", stored, err)
	}
	other := f.creation(f.newApplication("api"))
	other.Idempotency = key()
	if err := f.store.Create(ctx, other); !errors.Is(err, jobs.ErrDuplicateKey) {
		t.Fatalf("used key: %v", err)
	}
	if n := f.count("jobs"); n != 1 {
		t.Errorf("%d jobs after a duplicate key", n)
	}
	// An expired key is taken over.
	other.ExpiredBefore = f.now.Add(time.Second)
	if err := f.store.Create(ctx, other); err != nil {
		t.Fatalf("expired key: %v", err)
	}
	if err := f.store.PurgeIdempotency(ctx, since); err != nil || f.count("idempotency_keys") != 1 {
		t.Errorf("purge of nothing: %v", err)
	}
	if err := f.store.PurgeIdempotency(ctx, f.now); err != nil || f.count("idempotency_keys") != 0 {
		t.Errorf("purge: %v", err)
	}
}

// race runs n calls at once and counts those that succeed. All others must fail
// with refused.
func race(t *testing.T, n int, refused error, call func() error) int {
	t.Helper()
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = call() })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, refused):
			t.Errorf("unexpected: %v", err)
		}
	}
	return won
}

func TestConcurrentCreate(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if won := race(t, 12, jobs.ErrBusy, func() error { return f.store.Create(ctx, f.creation(f.application)) }); won != 1 {
		t.Errorf("%d jobs for one application", won)
	}
	apps := []uuid.UUID{f.newApplication("a1"), f.newApplication("a2"), f.newApplication("a3"), f.newApplication("a4")}
	var next sync.Mutex
	i := 0
	if won := race(t, len(apps), jobs.ErrDuplicateKey, func() error {
		next.Lock()
		c := f.creation(apps[i])
		i++
		next.Unlock()
		c.Idempotency = &jobs.Idempotency{UserID: f.user, Key: "k", RequestHash: []byte{1}}
		return f.store.Create(ctx, c)
	}); won != 1 {
		t.Errorf("%d creations for one key", won)
	}
}

func TestConcurrentClaim(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	c := f.create(f.application)
	taken := errors.New("taken")
	if won := race(t, 12, taken, func() error {
		_, err := f.store.Update(ctx, c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
			if r.Job.Status != jobs.Pending {
				return jobs.Effects{}, taken
			}
			r.Job.Status = jobs.Dispatched
			r.Job.OfferCount++
			return jobs.Effects{}, nil
		})
		return err
	}); won != 1 {
		t.Errorf("claimed %d times", won)
	}
}

// A result that activates a deployment while the next one is being requested
// must not deadlock. The trigger widens the window between the two writes.
func TestActivateWhileCreating(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c := f.create(f.application)
	f.exec(`CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(1); RETURN NEW; END'`)
	f.exec(`CREATE TRIGGER slow AFTER UPDATE ON jobs FOR EACH ROW EXECUTE FUNCTION slow()`)

	finished := make(chan error, 1)
	go func() {
		_, err := f.store.Update(ctx, c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
			jobs.Finish(r, jobs.Succeeded, "", "", f.now)
			return jobs.Effects{Activate: true}, nil
		})
		finished <- err
	}()
	time.Sleep(400 * time.Millisecond)
	if err := f.store.Create(ctx, f.creation(f.application)); err != nil && !errors.Is(err, jobs.ErrBusy) {
		t.Errorf("create: %v", err)
	}
	if err := <-finished; err != nil {
		t.Errorf("finish: %v", err)
	}
}

// finish ends a job without a deployment with the given effects.
func (f *fixture) finish(c *jobs.Creation, status jobs.Status, effects jobs.Effects) {
	f.t.Helper()
	_, err := f.store.Update(f.t.Context(), c.Job.ID, func(r *jobs.Record) (jobs.Effects, error) {
		jobs.Finish(r, status, "", "", f.now)
		return effects, nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) light(kind jobs.Type, params string) *jobs.Creation {
	f.t.Helper()
	c := &jobs.Creation{Job: jobs.Job{ID: newID(), ServerID: f.server, ApplicationID: f.application, Type: kind,
		Status: jobs.Pending, Params: []byte(params), NotAfter: f.now.Add(time.Minute), CreatedAt: time.Now()}}
	if err := f.store.Create(f.t.Context(), c); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func TestVolumesAndActions(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	v := jobs.Volume{ID: newID(), ApplicationID: f.application, Name: "data", MountPath: "/data", CreatedAt: f.now}
	if err := f.store.CreateVolume(ctx, v, f.event()...); err != nil {
		t.Fatal(err)
	}
	for _, clash := range []jobs.Volume{{ID: newID(), ApplicationID: f.application, Name: "data", MountPath: "/b"},
		{ID: newID(), ApplicationID: f.application, Name: "b", MountPath: "/data"}} {
		if err := f.store.CreateVolume(ctx, clash); !errors.Is(err, jobs.ErrVolumeExists) {
			t.Errorf("clash: %v", err)
		}
	}

	if _, err := f.store.LastAction(ctx, f.application); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("last action: %v", err)
	}
	refused := errors.New("refused")
	err := f.store.Create(ctx, &jobs.Creation{
		Job:   jobs.Job{ID: newID(), ServerID: f.server, ApplicationID: f.application, Type: jobs.Stop, NotAfter: f.now, CreatedAt: f.now},
		Check: func(a jobs.App) error { return refused },
	})
	if !errors.Is(err, refused) || f.count("jobs") != 0 {
		t.Fatalf("check: %v", err)
	}

	f.succeed(f.create(f.application))
	f.finish(f.light(jobs.Stop, "{}"), jobs.Succeeded, jobs.Effects{Observed: jobs.StatusStopped})
	if app, err := f.store.App(ctx, f.application); err != nil || app.ObservedStatus != jobs.StatusStopped {
		t.Fatalf("stopped: %+v %v", app, err)
	}

	remove := f.light(jobs.RemoveVolume, `{"volume_id":"`+v.ID.String()+`"}`)
	if list, err := f.store.Volumes(ctx, f.application); err != nil || len(list) != 1 || !list[0].Deleting {
		t.Fatalf("deleting: %+v %v", list, err)
	}
	f.finish(remove, jobs.Succeeded, jobs.Effects{RemovedVolume: uuid.NullUUID{UUID: v.ID, Valid: true}})
	if _, err := f.store.Volume(ctx, v.ID); !errors.Is(err, jobs.ErrNotFound) {
		t.Errorf("volume: %v", err)
	}
	app, err := f.store.App(ctx, f.application)
	if err != nil || app.ObservedStatus != jobs.StatusNotDeployed || !app.ActiveDeploymentID.Valid {
		t.Fatalf("after removal: %+v %v", app, err)
	}
	if last, err := f.store.LastAction(ctx, f.application); err != nil || last.ID != remove.Job.ID {
		t.Errorf("last action: %+v %v", last, err)
	}
}

func TestRemovalsDueAndImageRelease(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	c := f.create(f.application)
	f.succeed(c)
	f.finish(f.light(jobs.Restart, "{}"), jobs.Succeeded, jobs.Effects{ReleaseImage: "img1"})
	if info, err := f.store.Deployment(ctx, c.Deployment.ID); err != nil || info.ImageRetained {
		t.Fatalf("released: %v %v", info.ImageRetained, err)
	}

	f.exec("UPDATE applications SET deleted_at = $2 WHERE id = $1", f.application, f.now)
	due := func(before time.Time) []jobs.Removal {
		t.Helper()
		list, err := f.store.RemovalsDue(ctx, before)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	later := f.now.Add(time.Hour)
	if got := due(later); len(got) != 1 || got[0].ApplicationID != f.application {
		t.Fatalf("without any job: %+v", got)
	}
	attempt := &jobs.Creation{AnyApplication: true, Job: jobs.Job{ID: newID(), ServerID: f.server, ApplicationID: f.application,
		Type: jobs.RemoveApplication, Params: []byte(`{"delete_volumes": true}`), NotAfter: later, CreatedAt: f.now}}
	if err := f.store.Create(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	if got := due(later); len(got) != 0 {
		t.Fatalf("while open: %+v", got)
	}
	f.finish(attempt, jobs.Failed, jobs.Effects{})
	if got := due(later); len(got) != 1 || string(got[0].Params) != `{"delete_volumes": true}` {
		t.Fatalf("after failure: %+v", got)
	}
	f.exec("UPDATE jobs SET status = 'succeeded' WHERE id = $1", attempt.Job.ID)
	if got := due(later); len(got) != 0 {
		t.Fatalf("confirmed: %+v", got)
	}
}
