// Package jobstest holds in memory versions of the job and log stores for
// tests.
package jobstest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/logs"
)

// Store implements jobs.Store and logs.Store. Fill the maps before use.
type Store struct {
	mu          sync.Mutex
	Apps        map[uuid.UUID]jobs.App
	Roles       map[[2]uuid.UUID]string // project, user
	AppVolumes  map[uuid.UUID][]jobs.Volume
	Generations map[uuid.UUID]int64
	Events      []audit.Event
	Observed    map[uuid.UUID]string

	order       []uuid.UUID // job IDs, oldest first
	jobs        map[uuid.UUID]jobs.Job
	deployments map[uuid.UUID]jobs.Deployment
	keys        map[string]jobs.Idempotency
	lines       map[uuid.UUID][]logs.Line
	truncated   map[uuid.UUID]bool
}

var (
	_ jobs.Store = (*Store)(nil)
	_ logs.Store = (*Store)(nil)
)

// New returns an empty Store.
func New() *Store {
	return &Store{
		Apps: map[uuid.UUID]jobs.App{}, Roles: map[[2]uuid.UUID]string{}, AppVolumes: map[uuid.UUID][]jobs.Volume{},
		Generations: map[uuid.UUID]int64{}, Observed: map[uuid.UUID]string{},
		jobs: map[uuid.UUID]jobs.Job{}, deployments: map[uuid.UUID]jobs.Deployment{},
		keys: map[string]jobs.Idempotency{}, lines: map[uuid.UUID][]logs.Line{}, truncated: map[uuid.UUID]bool{},
	}
}

// Create implements jobs.Store.
func (s *Store) Create(_ context.Context, c *jobs.Creation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.AnyApplication {
		app, ok := s.Apps[c.Job.ApplicationID]
		if !ok {
			return jobs.ErrNotFound
		}
		if c.Check != nil {
			if err := c.Check(app); err != nil {
				return err
			}
		}
	}
	for _, j := range s.jobs {
		if j.ApplicationID == c.Job.ApplicationID && j.Status.Open() {
			return jobs.ErrBusy
		}
	}
	if d := c.Deployment; d != nil {
		d.Number = 1
		for _, other := range s.deployments {
			if other.ApplicationID == d.ApplicationID {
				d.Number = max(d.Number, other.Number+1)
			}
		}
		if k := c.Idempotency; k != nil {
			id := k.UserID.String() + k.Key
			if _, taken := s.keys[id]; taken {
				return jobs.ErrDuplicateKey
			}
			var err error
			if k.Response, err = c.Answer(*d); err != nil {
				return err
			}
			s.keys[id] = *k
		}
		s.deployments[d.ID] = *d
	}
	s.jobs[c.Job.ID] = c.Job
	s.order = append(s.order, c.Job.ID)
	s.Events = append(s.Events, c.Events...)
	return nil
}

func (s *Store) record(id uuid.UUID) (jobs.Record, error) {
	j, ok := s.jobs[id]
	if !ok {
		return jobs.Record{}, jobs.ErrNotFound
	}
	r := jobs.Record{Job: j}
	if j.DeploymentID.Valid {
		d := s.deployments[j.DeploymentID.UUID]
		r.Deployment = &d
	}
	return r, nil
}

// Update implements jobs.Store.
func (s *Store) Update(_ context.Context, id uuid.UUID, change func(*jobs.Record) (jobs.Effects, error)) (jobs.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.record(id)
	if err != nil {
		return jobs.Record{}, err
	}
	effects, err := change(&r)
	if err != nil {
		return r, err
	}
	s.jobs[id] = r.Job
	if d := r.Deployment; d != nil {
		s.deployments[d.ID] = *d
		if app, ok := s.Apps[d.ApplicationID]; ok && effects.Activate {
			if !app.ActiveDeploymentID.Valid || s.deployments[app.ActiveDeploymentID.UUID].Number <= d.Number {
				app.ActiveDeploymentID, app.ObservedStatus = uuid.NullUUID{UUID: d.ID, Valid: true}, "running"
				s.Apps[d.ApplicationID] = app
			}
		}
	}
	s.apply(r.Job.ApplicationID, effects)
	s.Events = append(s.Events, effects.Events...)
	return r, nil
}

func (s *Store) apply(id uuid.UUID, e jobs.Effects) {
	app, ok := s.Apps[id]
	if ok && e.Observed != "" {
		app.ObservedStatus = e.Observed
	}
	if e.RemovedVolume.Valid {
		app.ObservedStatus = jobs.StatusNotDeployed
		s.AppVolumes[id] = slices.DeleteFunc(s.AppVolumes[id], func(v jobs.Volume) bool { return v.ID == e.RemovedVolume.UUID })
	}
	if ok {
		s.Apps[id] = app
	}
	if e.RemovedData {
		delete(s.AppVolumes, id)
	}
	for depID, d := range s.deployments {
		if e.ReleaseImage != "" && d.ApplicationID == id && d.ImageID == e.ReleaseImage {
			d.ImageRetained = false
			s.deployments[depID] = d
		}
	}
}

// Job implements jobs.Store.
func (s *Store) Job(_ context.Context, id uuid.UUID) (jobs.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.record(id)
}

// DeploymentJob implements jobs.Store.
func (s *Store) DeploymentJob(_ context.Context, id uuid.UUID) (jobs.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.DeploymentID.Valid && j.DeploymentID.UUID == id {
			return j, nil
		}
	}
	return jobs.Job{}, jobs.ErrNotFound
}

func (s *Store) open(match func(jobs.Job) bool) []jobs.Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []jobs.Job
	for _, id := range s.order {
		if j := s.jobs[id]; j.Status.Open() && match(j) {
			out = append(out, j)
		}
	}
	return out
}

// ServerJobs implements jobs.Store.
func (s *Store) ServerJobs(_ context.Context, id uuid.UUID) ([]jobs.Job, error) {
	return s.open(func(j jobs.Job) bool { return j.ServerID == id }), nil
}

// ApplicationJobs implements jobs.Store.
func (s *Store) ApplicationJobs(_ context.Context, id uuid.UUID) ([]jobs.Job, error) {
	return s.open(func(j jobs.Job) bool { return j.ApplicationID == id }), nil
}

// Expired implements jobs.Store.
func (s *Store) Expired(_ context.Context, now time.Time) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for _, j := range s.open(func(j jobs.Job) bool { return !j.NotAfter.After(now) }) {
		ids = append(ids, j.ID)
	}
	return ids, nil
}

func (s *Store) info(d jobs.Deployment) jobs.Info {
	app := s.Apps[d.ApplicationID]
	return jobs.Info{Deployment: d, TriggeredByName: "Dev", ProjectID: app.ProjectID, ServerID: app.ServerID, ServerOnline: app.ServerOnline}
}

// Deployment implements jobs.Store.
func (s *Store) Deployment(_ context.Context, id uuid.UUID) (jobs.Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.deployments[id]
	if _, app := s.Apps[d.ApplicationID]; !ok || !app {
		return jobs.Info{}, jobs.ErrNotFound
	}
	return s.info(d), nil
}

// Deployments implements jobs.Store.
func (s *Store) Deployments(_ context.Context, app, before uuid.UUID, limit int) ([]jobs.Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []jobs.Info
	for _, d := range s.deployments {
		if d.ApplicationID == app && (before == uuid.Nil || d.ID.String() < before.String()) {
			out = append(out, s.info(d))
		}
	}
	slices.SortFunc(out, func(a, b jobs.Info) int { return b.Number - a.Number })
	return out[:min(len(out), limit)], nil
}

// App implements jobs.Store.
func (s *Store) App(_ context.Context, id uuid.UUID) (jobs.App, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	app, ok := s.Apps[id]
	if !ok {
		return jobs.App{}, jobs.ErrNotFound
	}
	return app, nil
}

// Role implements jobs.Store.
func (s *Store) Role(_ context.Context, project, user uuid.UUID) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Roles[[2]uuid.UUID{project, user}], nil
}

// Volumes implements jobs.Store.
func (s *Store) Volumes(_ context.Context, id uuid.UUID) ([]jobs.Volume, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.AppVolumes[id], nil
}

// Volume implements jobs.Store.
func (s *Store) Volume(_ context.Context, id uuid.UUID) (jobs.Volume, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, volumes := range s.AppVolumes {
		for _, v := range volumes {
			if v.ID == id {
				return v, nil
			}
		}
	}
	return jobs.Volume{}, jobs.ErrNotFound
}

// CreateVolume implements jobs.Store.
func (s *Store) CreateVolume(_ context.Context, v jobs.Volume, events ...audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.AppVolumes[v.ApplicationID] {
		if o.Name == v.Name || o.MountPath == v.MountPath {
			return jobs.ErrVolumeExists
		}
	}
	s.AppVolumes[v.ApplicationID] = append(s.AppVolumes[v.ApplicationID], v)
	s.Events = append(s.Events, events...)
	return nil
}

// LastAction implements jobs.Store.
func (s *Store) LastAction(_ context.Context, id uuid.UUID) (jobs.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.order) - 1; i >= 0; i-- {
		jobID := s.order[i]
		j := s.jobs[jobID]
		if j.ApplicationID == id && j.Type != jobs.Deploy && j.Type != jobs.RemoveApplication {
			return j, nil
		}
	}
	return jobs.Job{}, jobs.ErrNotFound
}

// RemovalsDue implements jobs.Store. The SQL store has the real rule.
func (s *Store) RemovalsDue(context.Context, time.Time) ([]jobs.Removal, error) { return nil, nil }

// RoutesGeneration implements jobs.Store.
func (s *Store) RoutesGeneration(_ context.Context, id uuid.UUID) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Generations[id], nil
}

// SetObserved implements jobs.Store.
func (s *Store) SetObserved(_ context.Context, _, app, _ uuid.UUID, status string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Observed[app] = status
	return nil
}

// Idempotency implements jobs.Store.
func (s *Store) Idempotency(_ context.Context, user uuid.UUID, key string, _ time.Time) (jobs.Idempotency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.keys[user.String()+key]
	if !ok {
		return jobs.Idempotency{}, jobs.ErrNotFound
	}
	return k, nil
}

// PurgeIdempotency implements jobs.Store.
func (s *Store) PurgeIdempotency(context.Context, time.Time) error { return nil }

// Append implements logs.Store.
func (s *Store) Append(_ context.Context, id uuid.UUID, lines []logs.Line, limit int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for _, l := range s.lines[id] {
		total += int64(len(l.Content))
	}
	for _, l := range lines {
		if s.truncated[id] {
			break
		}
		if slices.ContainsFunc(s.lines[id], func(o logs.Line) bool { return o.Seq == l.Seq }) {
			continue
		}
		if total+int64(len(l.Content)) > limit {
			s.truncated[id] = true
			break
		}
		s.lines[id] = append(s.lines[id], l)
		total += int64(len(l.Content))
	}
	slices.SortFunc(s.lines[id], func(a, b logs.Line) int { return int(a.Seq - b.Seq) })
	return nil
}

// Lines implements logs.Store.
func (s *Store) Lines(_ context.Context, id uuid.UUID, after int64, limit int) ([]logs.Line, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []logs.Line
	for _, l := range s.lines[id] {
		if l.Seq > after && len(out) < limit {
			out = append(out, l)
		}
	}
	return out, nil
}

// Truncated implements logs.Store.
func (s *Store) Truncated(_ context.Context, id uuid.UUID) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.truncated[id], nil
}
