// Package deployments is the deployment API: creating, reading and cancelling,
// and the removal of applications. See docs/04-api/deployment-api.md.
package deployments

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/logs"
	"github.com/coxess/forgecloud/internal/server/ratelimit"
	"github.com/coxess/forgecloud/internal/server/secrets"
)

const (
	// perHour is the deployment limit of docs/04-api/api-overview.md.
	perHour = 20
	// keyLifetime is how long an idempotency key returns the first answer.
	keyLifetime = 24 * time.Hour
)

// Apps supplies the current configuration of an application. It does not
// authorize.
type Apps interface {
	Settings(ctx context.Context, applicationID uuid.UUID) (applications.Application, error)
	Env(ctx context.Context, applicationID uuid.UUID) ([]applications.Variable, error)
}

// Agents reaches connected agents.
type Agents interface {
	// Wake lets the stream of a server look for work.
	Wake(serverID uuid.UUID)
	// Cancel asks a connected agent to stop a job.
	Cancel(serverID uuid.UUID, jobID uuid.UUID)
}

// View is a deployment as clients see it.
type View struct {
	ID              uuid.UUID  `json:"id"`
	ApplicationID   uuid.UUID  `json:"application_id"`
	Number          int        `json:"number"`
	Type            string     `json:"type"`
	Status          string     `json:"status"`
	GitBranch       string     `json:"git_branch"`
	CommitSHA       string     `json:"commit_sha"`
	SourceID        *uuid.UUID `json:"source_deployment_id"`
	ErrorCode       string     `json:"error_code"`
	ErrorMessage    string     `json:"error_message"`
	ErrorPhase      string     `json:"error_phase"`
	CanRollBackTo   bool       `json:"can_roll_back_to"`
	ServerOnline    bool       `json:"server_online"`
	TriggeredBy     uuid.UUID  `json:"triggered_by"`
	TriggeredByName string     `json:"triggered_by_name"`
	CreatedAt       time.Time  `json:"created_at"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
}

func view(i jobs.Info) View {
	v := View{
		ID: i.ID, ApplicationID: i.ApplicationID, Number: i.Number, Type: i.Type, Status: i.Status,
		GitBranch: i.GitBranch, CommitSHA: i.CommitSHA, ErrorCode: i.ErrorCode, ErrorMessage: i.ErrorMessage,
		ErrorPhase:    i.Settings.FailedPhase,
		CanRollBackTo: i.Status == string(jobs.Succeeded) && i.ImageRetained,
		ServerOnline:  i.ServerOnline, TriggeredBy: i.TriggeredBy, TriggeredByName: i.TriggeredByName,
		CreatedAt: i.CreatedAt, StartedAt: i.StartedAt, FinishedAt: i.FinishedAt,
	}
	if i.SourceID.Valid {
		v.SourceID = &i.SourceID.UUID
	}
	return v
}

// Service is the deployment API.
type Service struct {
	store  jobs.Store
	logs   logs.Store
	apps   Apps
	agents Agents
	box    *secrets.Box
	audit  *audit.Recorder
	log    *slog.Logger
	now    func() time.Time
	limit  *ratelimit.Limiter
}

// NewService returns a Service.
func NewService(store jobs.Store, logStore logs.Store, apps Apps, agents Agents, box *secrets.Box, recorder *audit.Recorder, log *slog.Logger, now func() time.Time) *Service {
	return &Service{store: store, logs: logStore, apps: apps, agents: agents, box: box, audit: recorder, log: log, now: now,
		limit: ratelimit.New(perHour, time.Hour, now)}
}

// Allow applies the deployment rate limit of a user.
func (s *Service) Allow(userID uuid.UUID) (bool, time.Duration) {
	return s.limit.Allow(userID.String())
}

var errNotFound = apperr.New(apperr.NotFound, "Not found.")

// Authorize checks an action on a project.
func (s *Service) Authorize(ctx context.Context, p authz.Principal, action authz.Action, projectID uuid.UUID) error {
	role, err := s.store.Role(ctx, projectID, p.UserID)
	if err != nil {
		return fmt.Errorf("read project role: %w", err)
	}
	return authz.Authorize(p, action, authz.Project(authz.ProjectRole(role)))
}

// Application authorizes an action on an application and returns where it runs.
func (s *Service) Application(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) (jobs.App, error) {
	app, err := s.store.App(ctx, id)
	if errors.Is(err, jobs.ErrNotFound) {
		return jobs.App{}, errNotFound
	}
	if err != nil {
		return jobs.App{}, fmt.Errorf("read application: %w", err)
	}
	return app, s.Authorize(ctx, p, action, app.ProjectID)
}

func (s *Service) info(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) (jobs.Info, error) {
	info, err := s.store.Deployment(ctx, id)
	if errors.Is(err, jobs.ErrNotFound) {
		return jobs.Info{}, errNotFound
	}
	if err != nil {
		return jobs.Info{}, fmt.Errorf("read deployment: %w", err)
	}
	return info, s.Authorize(ctx, p, action, info.ProjectID)
}

// Get returns one deployment.
func (s *Service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (View, error) {
	info, err := s.info(ctx, p, authz.ProjectRead, id)
	if err != nil {
		return View{}, err
	}
	return view(info), nil
}

// Active returns a deployment for a caller that has authorized already.
func (s *Service) Active(ctx context.Context, id uuid.UUID) (View, error) {
	info, err := s.store.Deployment(ctx, id)
	if err != nil {
		return View{}, fmt.Errorf("read deployment: %w", err)
	}
	return view(info), nil
}

// List returns the history of an application, newest first, and whether there
// is more.
func (s *Service) List(ctx context.Context, p authz.Principal, applicationID uuid.UUID, limit int, before uuid.UUID) ([]View, bool, error) {
	if _, err := s.Application(ctx, p, authz.ProjectRead, applicationID); err != nil {
		return nil, false, err
	}
	rows, err := s.store.Deployments(ctx, applicationID, before, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("list deployments: %w", err)
	}
	more := len(rows) > limit
	rows = rows[:min(len(rows), limit)]
	out := make([]View, len(rows))
	for i, r := range rows {
		out[i] = view(r)
	}
	return out, more, nil
}

// Request asks for a deployment.
type Request struct {
	Type   string
	Source *uuid.UUID
	// Key is the Idempotency-Key header, empty without one.
	Key string
}

var (
	errBusy     = apperr.New(apperr.OperationInProgress, "Another operation on this application is in progress.")
	errMismatch = apperr.New(apperr.IdempotencyMismatch, "This idempotency key was used for a different request.")
	errNoImage  = apperr.New(apperr.ImageNotAvailable, "The image of that deployment is no longer available.")
)

// Create queues a deployment.
func (s *Service) Create(ctx context.Context, p authz.Principal, applicationID uuid.UUID, req Request) (View, error) {
	app, err := s.Application(ctx, p, authz.Deploy, applicationID)
	if err != nil {
		return View{}, err
	}
	now := s.now()
	since := now.Add(-keyLifetime)
	var key *jobs.Idempotency
	if req.Key != "" {
		body, err := json.Marshal([]any{applicationID, req.Type, req.Source})
		if err != nil {
			return View{}, err
		}
		hash := sha256.Sum256(body)
		key = &jobs.Idempotency{UserID: p.UserID, Key: req.Key, RequestHash: hash[:]}
		if v, found, err := s.replay(ctx, key, since); found || err != nil {
			return v, err
		}
	}
	dep, err := s.snapshot(ctx, app, applicationID, req)
	if err != nil {
		return View{}, err
	}
	dep.TriggeredBy, dep.CreatedAt = p.UserID, now.UTC().Truncate(time.Microsecond)

	job := jobs.Job{
		ID: uuid.Must(uuid.NewV7()), ServerID: app.ServerID, ApplicationID: applicationID,
		DeploymentID: uuid.NullUUID{UUID: dep.ID, Valid: true}, Type: jobs.Deploy, Status: jobs.Pending,
		NotAfter: now.Add(jobs.DeployQueueDeadline), RequestedBy: uuid.NullUUID{UUID: p.UserID, Valid: true}, CreatedAt: dep.CreatedAt,
	}
	event := audit.New(ctx, now, "deployment.create", "deployment").ByUser(p.UserID).On(dep.ID).With("type", req.Type)
	event.ProjectID = uuid.NullUUID{UUID: app.ProjectID, Valid: true}
	creation := &jobs.Creation{
		Job: job, Deployment: &dep, Idempotency: key, ExpiredBefore: since, Events: []audit.Event{event},
		Answer: func(d jobs.Deployment) ([]byte, error) {
			// The answer names the user by ID. The name is read when replayed.
			return json.Marshal(view(jobs.Info{Deployment: d, ServerOnline: app.ServerOnline}))
		},
	}
	switch err := s.store.Create(ctx, creation); {
	case errors.Is(err, jobs.ErrNotFound):
		return View{}, errNotFound
	case errors.Is(err, jobs.ErrBusy), errors.Is(err, jobs.ErrDuplicateKey):
		// A concurrent request with the same key may have won.
		if key != nil {
			if v, found, err := s.replay(ctx, key, since); found || err != nil {
				return v, err
			}
		}
		return View{}, errBusy
	case err != nil:
		return View{}, fmt.Errorf("create deployment: %w", err)
	}
	s.audit.Committed(ctx, event)
	s.agents.Wake(app.ServerID)
	info, err := s.store.Deployment(ctx, dep.ID)
	if err != nil {
		return View{}, fmt.Errorf("read deployment: %w", err)
	}
	return view(info), nil
}

func (s *Service) replay(ctx context.Context, key *jobs.Idempotency, since time.Time) (View, bool, error) {
	stored, err := s.store.Idempotency(ctx, key.UserID, key.Key, since)
	if errors.Is(err, jobs.ErrNotFound) {
		return View{}, false, nil
	}
	if err != nil {
		return View{}, false, fmt.Errorf("read idempotency key: %w", err)
	}
	if string(stored.RequestHash) != string(key.RequestHash) {
		return View{}, false, errMismatch
	}
	var v View
	if err := json.Unmarshal(stored.Response, &v); err != nil {
		return View{}, false, fmt.Errorf("read stored answer: %w", err)
	}
	if current, err := s.store.Deployment(ctx, v.ID); err == nil {
		v.TriggeredByName = current.TriggeredByName
	}
	return v, true, nil
}

// snapshot builds the new deployment with the configuration it will run.
func (s *Service) snapshot(ctx context.Context, app jobs.App, applicationID uuid.UUID, req Request) (jobs.Deployment, error) {
	dep := jobs.Deployment{ID: uuid.Must(uuid.NewV7()), ApplicationID: applicationID, Type: req.Type, Status: jobs.Queued}
	if req.Type != jobs.Rollback && req.Source != nil {
		return dep, apperr.InvalidField("source_deployment_id", "not_allowed", "Only a rollback takes a source deployment.")
	}
	current, err := s.apps.Settings(ctx, applicationID)
	if err != nil {
		return dep, err
	}

	var source jobs.Deployment
	switch req.Type {
	case jobs.Build:
	case jobs.Redeploy:
		if !app.ActiveDeploymentID.Valid {
			return dep, apperr.New(apperr.NoActiveDeployment, "There is no active deployment to redeploy.")
		}
		info, err := s.store.Deployment(ctx, app.ActiveDeploymentID.UUID)
		if err != nil {
			return dep, fmt.Errorf("read active deployment: %w", err)
		}
		source = info.Deployment
	case jobs.Rollback:
		if req.Source == nil {
			return dep, apperr.InvalidField("source_deployment_id", "required", "Choose a deployment to roll back to.")
		}
		info, err := s.store.Deployment(ctx, *req.Source)
		if err != nil && !errors.Is(err, jobs.ErrNotFound) {
			return dep, fmt.Errorf("read source deployment: %w", err)
		}
		if err != nil || info.ApplicationID != applicationID || info.Status != string(jobs.Succeeded) {
			return dep, apperr.InvalidField("source_deployment_id", "not_successful", "Choose a successful deployment of this application.")
		}
		source = info.Deployment
	default:
		return dep, apperr.InvalidField("type", "invalid", "Unknown deployment type.")
	}
	if req.Type != jobs.Build {
		if !source.ImageRetained || source.ImageID == "" {
			return dep, errNoImage
		}
		dep.SourceID = uuid.NullUUID{UUID: source.ID, Valid: true}
		dep.ImageID, dep.CommitSHA, dep.GitBranch = source.ImageID, source.CommitSHA, source.GitBranch
	}

	if req.Type == jobs.Rollback {
		dep.Settings, dep.ConfigVersion = source.Settings, source.ConfigVersion
		dep.Settings.FailedPhase = ""
		plain, err := s.box.Open(source.EnvEnc, envAAD(source.ID))
		if err != nil {
			return dep, fmt.Errorf("open variables: %w", err)
		}
		dep.EnvEnc, err = s.box.Seal(plain, envAAD(dep.ID))
		clear(plain)
		return dep, err
	}

	dep.ConfigVersion = current.ConfigVersion
	dep.Settings = jobs.Settings{
		ProjectID: current.ProjectID, Slug: current.Slug, GitURL: current.GitURL, GitBranch: current.GitBranch,
		ContextDir: current.ContextDir, DockerfilePath: current.DockerfilePath, ContainerPort: current.ContainerPort,
		HealthTimeout: current.HealthTimeoutSeconds, MemoryMB: current.MemoryMB, CPUMillis: current.CPUMillis,
	}
	if current.HealthPath != nil {
		dep.Settings.HealthPath = *current.HealthPath
	}
	if req.Type == jobs.Build {
		dep.GitBranch = current.GitBranch
	}
	variables, err := s.apps.Env(ctx, applicationID)
	if err != nil {
		return dep, err
	}
	env := make([]jobs.EnvVar, len(variables))
	for i, v := range variables {
		env[i] = jobs.EnvVar{Key: v.Key, Value: v.Value.Expose(), AvailableAtBuild: v.AvailableAtBuild}
	}
	plain, err := json.Marshal(env)
	if err != nil {
		return dep, errors.New("encode variables")
	}
	dep.EnvEnc, err = s.box.Seal(plain, envAAD(dep.ID))
	clear(plain)
	return dep, err
}

func envAAD(id uuid.UUID) []byte {
	return secrets.AAD(jobs.EnvAADTable, jobs.EnvAADColumn, id.String())
}

var errNotCancellable = apperr.New(apperr.NotCancellable, "This deployment can no longer be cancelled.")

// Cancel stops a deployment. done is true when it was cancelled at once, and
// false while the agent is being asked.
func (s *Service) Cancel(ctx context.Context, p authz.Principal, id uuid.UUID) (v View, done bool, err error) {
	info, err := s.info(ctx, p, authz.Deploy, id)
	if err != nil {
		return View{}, false, err
	}
	job, err := s.store.DeploymentJob(ctx, id)
	if err != nil {
		return View{}, false, fmt.Errorf("read job: %w", err)
	}
	event := audit.New(ctx, s.now(), "deployment.cancel", "deployment").ByUser(p.UserID).On(id)
	event.ProjectID = uuid.NullUUID{UUID: info.ProjectID, Valid: true}
	_, err = s.store.Update(ctx, job.ID, func(r *jobs.Record) (jobs.Effects, error) {
		now := s.now()
		if !r.Job.Status.Open() || r.Deployment == nil || !jobs.Cancellable(r.Deployment.Status) {
			return jobs.Effects{}, errNotCancellable
		}
		if r.Job.CancelRequestedAt == nil {
			r.Job.CancelRequestedAt = &now
		}
		done = r.Job.Status == jobs.Pending && r.Job.OfferCount == 0
		if done {
			jobs.Finish(r, jobs.Cancelled, "", "", now)
		}
		return jobs.Effects{Events: []audit.Event{event}}, nil
	})
	if err != nil {
		return View{}, false, err
	}
	s.audit.Committed(ctx, event)
	if !done {
		s.agents.Cancel(job.ServerID, job.ID)
	}
	v, err = s.Active(ctx, id)
	return v, done, err
}

// Removed queues the removal of a deleted application from its server. It is
// the Removed hook of the applications service.
func (s *Service) Removed(ctx context.Context, r applications.Removal) error {
	open, err := s.store.ApplicationJobs(ctx, r.ApplicationID)
	if err != nil {
		return fmt.Errorf("list jobs: %w", err)
	}
	for _, job := range open {
		_, err := s.store.Update(ctx, job.ID, func(record *jobs.Record) (jobs.Effects, error) {
			if record.Job.Status.Open() {
				jobs.Finish(record, jobs.Cancelled, "", "", s.now())
			}
			return jobs.Effects{}, nil
		})
		if err != nil {
			return fmt.Errorf("cancel job: %w", err)
		}
		if job.Status != jobs.Pending {
			s.agents.Cancel(job.ServerID, job.ID)
		}
	}
	params, err := json.Marshal(jobs.RemoveParams{DeleteVolumes: r.DeleteVolumes, VolumeIDs: r.VolumeIDs})
	if err != nil {
		return err
	}
	now := s.now()
	err = s.store.Create(ctx, &jobs.Creation{
		AnyApplication: true,
		Job: jobs.Job{
			ID: uuid.Must(uuid.NewV7()), ServerID: r.ServerID, ApplicationID: r.ApplicationID,
			Type: jobs.RemoveApplication, Status: jobs.Pending, Params: params, NotAfter: now.Add(jobs.LightDeadline),
			RequestedBy: uuid.NullUUID{UUID: r.RequestedBy, Valid: r.RequestedBy != uuid.Nil}, CreatedAt: now,
		},
	})
	if err != nil {
		return fmt.Errorf("queue removal: %w", err)
	}
	s.agents.Wake(r.ServerID)
	return nil
}

// LogPage is a page of stored log lines.
type LogPage struct {
	Lines     []logs.Line
	NextAfter int64
	// Complete is set when the deployment is over and no line follows.
	Complete  bool
	Truncated bool
}

// Logs returns stored lines after a sequence number.
func (s *Service) Logs(ctx context.Context, p authz.Principal, id uuid.UUID, after int64, limit int) (LogPage, error) {
	info, err := s.info(ctx, p, authz.LogsRead, id)
	if err != nil {
		return LogPage{}, err
	}
	lines, err := s.logs.Lines(ctx, id, after, limit)
	if err != nil {
		return LogPage{}, fmt.Errorf("read log: %w", err)
	}
	truncated, err := s.logs.Truncated(ctx, id)
	if err != nil {
		return LogPage{}, fmt.Errorf("read log: %w", err)
	}
	page := LogPage{Lines: lines, NextAfter: after, Truncated: truncated}
	if len(lines) > 0 {
		page.NextAfter = lines[len(lines)-1].Seq
	}
	over := info.Status == string(jobs.Succeeded) || info.Status == string(jobs.Failed) || info.Status == string(jobs.Cancelled)
	page.Complete = over && len(lines) < limit
	return page, nil
}
