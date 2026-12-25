package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/secrets"
)

// GitAuth supplies the credential of an application when a build is offered.
type GitAuth interface {
	GitAuth(ctx context.Context, applicationID uuid.UUID) (*applications.GitAuth, error)
}

// Dispatcher moves jobs through their states according to what agents say.
type Dispatcher struct {
	store Store
	git   GitAuth
	box   *secrets.Box
	audit *audit.Recorder
	log   *slog.Logger
	now   func() time.Time
	// changed is told about every deployment whose state changed.
	changed func(deploymentID uuid.UUID)
}

// NewDispatcher returns a Dispatcher. changed may be nil.
func NewDispatcher(store Store, git GitAuth, box *secrets.Box, recorder *audit.Recorder, log *slog.Logger, now func() time.Time, changed func(uuid.UUID)) *Dispatcher {
	if changed == nil {
		changed = func(uuid.UUID) {}
	}
	return &Dispatcher{store: store, git: git, box: box, audit: recorder, log: log, now: now, changed: changed}
}

// errUnchanged ends an update that has nothing to store.
var errUnchanged = errors.New("unchanged")

// update applies change to a job and reports whether anything was stored.
func (d *Dispatcher) update(ctx context.Context, jobID uuid.UUID, change func(*Record) (Effects, error)) (bool, error) {
	var effects Effects
	record, err := d.store.Update(ctx, jobID, func(r *Record) (Effects, error) {
		var err error
		effects, err = change(r)
		return effects, err
	})
	if errors.Is(err, errUnchanged) || errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("update job %s: %w", jobID, err)
	}
	d.audit.Committed(ctx, effects.Events...)
	if record.Deployment != nil {
		d.changed(record.Deployment.ID)
	}
	return true, nil
}

// Finish ends a job and its deployment.
func Finish(r *Record, status Status, code, message string, now time.Time) {
	r.Job.Status, r.Job.ErrorCode, r.Job.ErrorMessage, r.Job.FinishedAt = status, code, message, &now
	if dep := r.Deployment; dep != nil {
		if status == Failed {
			dep.Settings.FailedPhase = dep.Status
		}
		dep.Status, dep.ErrorCode, dep.ErrorMessage, dep.FinishedAt = string(status), code, message, &now
	}
}

// open applies change to a job of the server that is still open.
func (d *Dispatcher) open(ctx context.Context, serverID uuid.UUID, jobID string, change func(*Record) (Effects, error)) error {
	id, err := uuid.Parse(jobID)
	if err != nil {
		return nil
	}
	_, err = d.update(ctx, id, func(r *Record) (Effects, error) {
		// An agent may only speak about its own jobs.
		if r.Job.ServerID != serverID || !r.Job.Status.Open() {
			return Effects{}, errUnchanged
		}
		return change(r)
	})
	return err
}

// start marks a job as taken by the agent and moves its deadline.
func (d *Dispatcher) start(r *Record) {
	now := d.now()
	r.Job.Status, r.Job.StartedAt = Running, &now
	r.Job.NotAfter = now.Add(LightDeadline)
	if dep := r.Deployment; dep != nil {
		r.Job.NotAfter = now.Add(DeployRunDeadline)
		dep.Status, dep.StartedAt = Preparing, &now
	}
}

// Accepted records that the agent took a job.
func (d *Dispatcher) Accepted(ctx context.Context, serverID uuid.UUID, jobID string) error {
	return d.open(ctx, serverID, jobID, func(r *Record) (Effects, error) {
		if r.Job.Status == Running {
			return Effects{}, errUnchanged
		}
		d.start(r)
		return Effects{}, nil
	})
}

// Rejected fails a job the agent refused.
func (d *Dispatcher) Rejected(ctx context.Context, serverID uuid.UUID, m *agentv1.JobRejected) error {
	return d.open(ctx, serverID, m.GetJobId(), func(r *Record) (Effects, error) {
		Finish(r, Failed, Clean(m.GetCode(), 64), Clean(m.GetMessage(), 2000), d.now())
		return Effects{}, nil
	})
}

var phaseNames = map[agentv1.DeploymentPhase]string{
	agentv1.DeploymentPhase_DEPLOYMENT_PHASE_PREPARING: Preparing,
	agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING:  Building,
	agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING:  Starting,
	agentv1.DeploymentPhase_DEPLOYMENT_PHASE_VERIFYING: Verifying,
	agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING:   Routing,
}

// Progress moves a deployment forward. It never goes back.
func (d *Dispatcher) Progress(ctx context.Context, serverID uuid.UUID, m *agentv1.JobProgress) error {
	return d.open(ctx, serverID, m.GetJobId(), func(r *Record) (Effects, error) {
		changed := false
		if r.Job.Status != Running {
			d.start(r)
			changed = true
		}
		if dep := r.Deployment; dep != nil {
			phase := phaseNames[m.GetPhase()]
			if phaseRank[phase] > phaseRank[dep.Status] {
				dep.Status, changed = phase, true
			}
			if sha := Clean(m.GetCommitSha(), 64); sha != "" && sha != dep.CommitSHA {
				dep.CommitSHA, changed = sha, true
			}
		}
		if !changed {
			return Effects{}, errUnchanged
		}
		return Effects{}, nil
	})
}

// Result stores the outcome of a job. The caller acknowledges it once this
// returns without an error, also when the job is unknown.
func (d *Dispatcher) Result(ctx context.Context, serverID uuid.UUID, m *agentv1.JobResult) error {
	id, err := uuid.Parse(m.GetJobId())
	if err != nil {
		return nil
	}
	for _, warning := range m.GetWarnings() {
		d.log.WarnContext(ctx, "job warning", slog.String("job_id", id.String()), slog.String("warning", Clean(warning, 1000)))
	}
	_, err = d.update(ctx, id, func(r *Record) (Effects, error) {
		if r.Job.ServerID != serverID {
			return Effects{}, errUnchanged
		}
		var effects Effects
		now := d.now()
		late := !r.Job.Status.Open()
		if r.Job.Type != Deploy {
			if late {
				return Effects{}, errUnchanged
			}
			if err := lightEffects(r.Job, m.GetOutcome(), &effects); err != nil {
				return Effects{}, err
			}
		}
		if late && (r.Job.Status != Failed || (r.Job.ErrorCode != CodeDeadline && r.Job.ErrorCode != CodeLost) ||
			m.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED || r.Deployment == nil || r.Deployment.ImageRetained) {
			return Effects{}, errUnchanged
		}
		if dep := r.Deployment; dep != nil {
			if sha := Clean(m.GetCommitSha(), 64); sha != "" {
				dep.CommitSHA = sha
			}
			if m.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED {
				if image := Clean(m.GetImageId(), 255); image != "" {
					dep.ImageID = image
				}
				dep.ImageRetained, effects.Activate = true, true
			}
		}
		switch {
		case late:
			// The job stays failed, but what runs is what the agent says.
			event := audit.New(ctx, now, "deployment.active.corrected", "deployment").ByAgent(serverID).On(r.Deployment.ID)
			event.ProjectID = uuid.NullUUID{UUID: r.Deployment.Settings.ProjectID, Valid: true}
			effects.Events = append(effects.Events, event)
		case m.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED:
			Finish(r, Succeeded, "", "", now)
		case m.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_CANCELLED:
			Finish(r, Cancelled, "", "", now)
		default:
			code := Clean(m.GetErrorCode(), 64)
			if code == "" {
				code = "internal_error"
			}
			Finish(r, Failed, code, Clean(m.GetErrorMessage(), 2000), now)
			if code == CodeNoImage && r.Deployment != nil {
				effects.ReleaseImage = r.Deployment.ImageID
			}
		}
		return effects, nil
	})
	return err
}

// lightEffects adds what a successful job without a deployment changes.
func lightEffects(job Job, outcome agentv1.JobOutcome, effects *Effects) error {
	if outcome != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED {
		return nil
	}
	switch job.Type {
	case Start, Restart:
		effects.Observed = StatusRunning
	case Stop:
		effects.Observed = StatusStopped
	case RemoveVolume:
		var p VolumeParams
		if err := json.Unmarshal(job.Params, &p); err != nil {
			return fmt.Errorf("read job parameters: %w", err)
		}
		effects.RemovedVolume = uuid.NullUUID{UUID: p.VolumeID, Valid: true}
	case RemoveApplication:
		var p RemoveParams
		if err := json.Unmarshal(job.Params, &p); err != nil {
			return fmt.Errorf("read job parameters: %w", err)
		}
		effects.RemovedData = p.DeleteVolumes
	}
	return nil
}

// Reconciliation is what a server must be told after Hello.
type Reconciliation struct {
	// Cancel are jobs the agent still runs that should stop.
	Cancel []string
}

// Reconcile compares the jobs of a server with the inventory of its agent.
func (d *Dispatcher) Reconcile(ctx context.Context, serverID uuid.UUID, hello *agentv1.Hello) (Reconciliation, error) {
	var out Reconciliation
	known := map[uuid.UUID]agentv1.JobOutcome{}
	for _, state := range hello.GetJobs() {
		if id, err := uuid.Parse(state.GetJobId()); err == nil {
			known[id] = state.GetOutcome()
		}
	}
	open, err := d.store.ServerJobs(ctx, serverID)
	if err != nil {
		return out, fmt.Errorf("list jobs: %w", err)
	}
	for _, job := range open {
		outcome, has := known[job.ID]
		delete(known, job.ID)
		_, err := d.update(ctx, job.ID, func(r *Record) (Effects, error) {
			switch {
			case !r.Job.Status.Open():
			case has && r.Job.Status != Running:
				d.start(r)
				return Effects{}, nil
			case has:
			case r.Job.Status == Running:
				Finish(r, Failed, CodeLost, "The agent no longer knows this job.", d.now())
				return Effects{}, nil
			case r.Job.Status == Dispatched && r.Job.CancelRequestedAt != nil:
				Finish(r, Cancelled, "", "", d.now())
				return Effects{}, nil
			case r.Job.Status == Dispatched && r.Job.OfferCount >= MaxOffers:
				Finish(r, Failed, CodeLost, "The agent did not answer the offers.", d.now())
				return Effects{}, nil
			case r.Job.Status == Dispatched:
				r.Job.Status, r.Job.DispatchedAt = Pending, nil
				return Effects{}, nil
			}
			return Effects{}, errUnchanged
		})
		if err != nil {
			return out, err
		}
		if has && outcome == agentv1.JobOutcome_JOB_OUTCOME_UNSPECIFIED && job.CancelRequestedAt != nil {
			out.Cancel = append(out.Cancel, job.ID.String())
		}
	}
	// What remains is running on the agent although it is over here.
	for id, outcome := range known {
		if outcome != agentv1.JobOutcome_JOB_OUTCOME_UNSPECIFIED {
			continue
		}
		record, err := d.store.Job(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("read job: %w", err)
		}
		if record.Job.ServerID == serverID && (record.Job.Status == Cancelled ||
			record.Job.Status == Failed && record.Job.ErrorCode == CodeDeadline) {
			out.Cancel = append(out.Cancel, id.String())
		}
	}
	return out, nil
}

var observedNames = map[agentv1.ApplicationStatus]string{
	agentv1.ApplicationStatus_APPLICATION_STATUS_RUNNING:   "running",
	agentv1.ApplicationStatus_APPLICATION_STATUS_UNHEALTHY: "unhealthy",
	agentv1.ApplicationStatus_APPLICATION_STATUS_CRASHED:   "crashed",
	agentv1.ApplicationStatus_APPLICATION_STATUS_STOPPED:   "stopped",
}

// Observed records the container states an agent reports.
func (d *Dispatcher) Observed(ctx context.Context, serverID uuid.UUID, containers []*agentv1.ContainerState) error {
	now := d.now()
	for _, c := range containers {
		app, appErr := uuid.Parse(c.GetApplicationId())
		dep, depErr := uuid.Parse(c.GetDeploymentId())
		status := observedNames[c.GetStatus()]
		if appErr != nil || depErr != nil || status == "" {
			continue
		}
		if err := d.store.SetObserved(ctx, serverID, app, dep, status, now); err != nil {
			return fmt.Errorf("record application status: %w", err)
		}
	}
	return nil
}

// RemovalRetry is how long a failed removal waits before the next attempt.
const RemovalRetry = time.Minute

// Swept is what agents must be told after a sweep.
type Swept struct {
	// Cancel are jobs an agent took that ran past their deadline.
	Cancel []Job
	// Wake are servers with new jobs.
	Wake []uuid.UUID
}

// Sweep fails jobs past their deadline and repeats unconfirmed removals.
func (d *Dispatcher) Sweep(ctx context.Context) (Swept, error) {
	var out Swept
	ids, err := d.store.Expired(ctx, d.now())
	if err != nil {
		return out, fmt.Errorf("list expired jobs: %w", err)
	}
	var errs []error
	for _, id := range ids {
		var expired Job
		var taken bool
		stored, err := d.update(ctx, id, func(r *Record) (Effects, error) {
			now := d.now()
			if !r.Job.Status.Open() || r.Job.NotAfter.After(now) {
				return Effects{}, errUnchanged
			}
			taken = r.Job.Status != Pending
			Finish(r, Failed, CodeDeadline, "The job did not finish in time.", now)
			expired = r.Job
			return Effects{}, nil
		})
		if stored && taken {
			out.Cancel = append(out.Cancel, expired)
		}
		errs = append(errs, err)
	}

	now := d.now()
	removals, err := d.store.RemovalsDue(ctx, now.Add(-RemovalRetry))
	if err != nil {
		return out, errors.Join(append(errs, fmt.Errorf("list removals: %w", err))...)
	}
	for _, r := range removals {
		err := d.store.Create(ctx, &Creation{
			AnyApplication: true,
			Job: Job{
				ID: uuid.Must(uuid.NewV7()), ServerID: r.ServerID, ApplicationID: r.ApplicationID,
				Type: RemoveApplication, Status: Pending, Params: r.Params, NotAfter: now.Add(LightDeadline), CreatedAt: now,
			},
		})
		switch {
		case errors.Is(err, ErrBusy):
		case err != nil:
			errs = append(errs, fmt.Errorf("repeat removal: %w", err))
		default:
			out.Wake = append(out.Wake, r.ServerID)
		}
	}
	return out, errors.Join(errs...)
}

// Offers returns the job offers that are due for a connected server and marks
// them dispatched. They hold secrets and must only be sent, never stored or
// logged.
func (d *Dispatcher) Offers(ctx context.Context, serverID uuid.UUID) ([]*agentv1.JobOffer, error) {
	open, err := d.store.ServerJobs(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	var offers []*agentv1.JobOffer
	for _, job := range open {
		now := d.now()
		if !due(job, now) {
			continue
		}
		if job.OfferCount >= MaxOffers {
			if _, err := d.update(ctx, job.ID, func(r *Record) (Effects, error) {
				if !due(r.Job, now) {
					return Effects{}, errUnchanged
				}
				Finish(r, Failed, CodeLost, "The agent did not answer the offers.", now)
				return Effects{}, nil
			}); err != nil {
				return offers, err
			}
			continue
		}
		record, err := d.store.Job(ctx, job.ID)
		if err != nil {
			return offers, fmt.Errorf("read job: %w", err)
		}
		offer, buildErr := d.offer(ctx, record)
		stored, err := d.update(ctx, job.ID, func(r *Record) (Effects, error) {
			if !due(r.Job, now) {
				return Effects{}, errUnchanged
			}
			if buildErr != nil {
				Finish(r, Failed, "internal_error", "The job could not be prepared.", now)
				return Effects{}, nil
			}
			r.Job.Status, r.Job.DispatchedAt = Dispatched, &now
			r.Job.OfferCount++
			return Effects{}, nil
		})
		if err != nil {
			return offers, err
		}
		if buildErr != nil {
			d.log.ErrorContext(ctx, "job not offered", slog.String("job_id", job.ID.String()), slog.Any("error", buildErr))
		} else if stored {
			offers = append(offers, offer)
		}
	}
	return offers, nil
}

func due(job Job, now time.Time) bool {
	if !job.NotAfter.After(now) || job.CancelRequestedAt != nil {
		return false
	}
	return job.Status == Pending ||
		(job.Status == Dispatched && job.DispatchedAt != nil && now.Sub(*job.DispatchedAt) >= ReofferAfter)
}

// VolumeParams are the parameters of a remove_volume job.
type VolumeParams struct {
	VolumeID uuid.UUID `json:"volume_id"`
}

// RemoveParams are the parameters of a remove_application job.
type RemoveParams struct {
	DeleteVolumes bool        `json:"delete_volumes"`
	VolumeIDs     []uuid.UUID `json:"volume_ids"`
}

func (d *Dispatcher) offer(ctx context.Context, r Record) (*agentv1.JobOffer, error) {
	offer := &agentv1.JobOffer{
		JobId:    r.Job.ID.String(),
		ServerId: r.Job.ServerID.String(),
		NotAfter: timestamppb.New(r.Job.NotAfter),
	}
	switch r.Job.Type {
	case Deploy:
		spec, err := d.deploySpec(ctx, r.Deployment)
		if err != nil {
			return nil, err
		}
		offer.Spec = &agentv1.JobOffer_Deploy{Deploy: spec}
	case RemoveApplication:
		var p RemoveParams
		if err := json.Unmarshal(r.Job.Params, &p); err != nil {
			return nil, fmt.Errorf("read job parameters: %w", err)
		}
		spec := &agentv1.RemoveApplicationSpec{ApplicationId: r.Job.ApplicationID.String(), DeleteVolumes: p.DeleteVolumes}
		for _, id := range p.VolumeIDs {
			spec.VolumeIds = append(spec.VolumeIds, id.String())
		}
		offer.Spec = &agentv1.JobOffer_RemoveApplication{RemoveApplication: spec}
	case Start:
		offer.Spec = &agentv1.JobOffer_Start{Start: &agentv1.StartSpec{ApplicationId: r.Job.ApplicationID.String()}}
	case Stop:
		offer.Spec = &agentv1.JobOffer_Stop{Stop: &agentv1.StopSpec{ApplicationId: r.Job.ApplicationID.String()}}
	case Restart:
		offer.Spec = &agentv1.JobOffer_Restart{Restart: &agentv1.RestartSpec{ApplicationId: r.Job.ApplicationID.String()}}
	case RemoveVolume:
		var p VolumeParams
		if err := json.Unmarshal(r.Job.Params, &p); err != nil {
			return nil, fmt.Errorf("read job parameters: %w", err)
		}
		offer.Spec = &agentv1.JobOffer_RemoveVolume{RemoveVolume: &agentv1.RemoveVolumeSpec{
			ApplicationId: r.Job.ApplicationID.String(), VolumeId: p.VolumeID.String(),
		}}
	default:
		return nil, fmt.Errorf("job type %q is not supported", r.Job.Type)
	}
	return offer, nil
}

var deployTypes = map[string]agentv1.DeploymentType{
	Build:    agentv1.DeploymentType_DEPLOYMENT_TYPE_BUILD,
	Redeploy: agentv1.DeploymentType_DEPLOYMENT_TYPE_REDEPLOY,
	Rollback: agentv1.DeploymentType_DEPLOYMENT_TYPE_ROLLBACK,
}

func (d *Dispatcher) deploySpec(ctx context.Context, dep *Deployment) (*agentv1.DeploySpec, error) {
	if dep == nil {
		return nil, errors.New("deploy job without a deployment")
	}
	s := dep.Settings
	plain, err := d.box.Open(dep.EnvEnc, secrets.AAD(EnvAADTable, EnvAADColumn, dep.ID.String()))
	if err != nil {
		return nil, fmt.Errorf("open variables: %w", err)
	}
	var env []EnvVar
	if err := json.Unmarshal(plain, &env); err != nil {
		return nil, errors.New("read variables")
	}
	volumes, err := d.store.Volumes(ctx, dep.ApplicationID)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	runtime := &agentv1.RuntimeSpec{
		ContainerPort:        uint32(s.ContainerPort),
		HealthPath:           s.HealthPath,
		HealthTimeoutSeconds: uint32(s.HealthTimeout),
		MemoryMb:             uint32(s.MemoryMB),
		CpuMillis:            uint32(s.CPUMillis),
	}
	for _, v := range env {
		runtime.Env = append(runtime.Env, &agentv1.EnvVar{Key: v.Key, Value: v.Value, AvailableAtBuild: v.AvailableAtBuild})
	}
	for _, v := range volumes {
		runtime.Volumes = append(runtime.Volumes, &agentv1.VolumeMount{VolumeId: v.ID.String(), MountPath: v.MountPath})
	}
	spec := &agentv1.DeploySpec{
		DeploymentId:    dep.ID.String(),
		ApplicationId:   dep.ApplicationID.String(),
		ProjectId:       s.ProjectID.String(),
		ApplicationSlug: s.Slug,
		Type:            deployTypes[dep.Type],
		Runtime:         runtime,
	}
	if dep.Type != Build {
		spec.ImageId = dep.ImageID
		return spec, nil
	}
	spec.Source = &agentv1.GitSource{
		Url: s.GitURL, Branch: dep.GitBranch, ContextDir: s.ContextDir, DockerfilePath: s.DockerfilePath,
	}
	auth, err := d.git.GitAuth(ctx, dep.ApplicationID)
	if err != nil {
		return nil, fmt.Errorf("read the git credential: %w", err)
	}
	// The snapshot may name another host than the current credential.
	if auth != nil && sameHost(s.GitURL, auth.Host) {
		spec.Source.Username, spec.Source.Token = auth.Username, auth.Token.Expose()
	}
	return spec, nil
}

// Clean bounds text from an agent. PostgreSQL rejects NUL bytes.
func Clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "")
	}
	return s
}

// sameHost reports whether a credential for host may be sent to the repository.
func sameHost(repository, host string) bool {
	u, err := url.Parse(repository)
	return err == nil && (strings.EqualFold(u.Host, host) || strings.EqualFold(u.Hostname(), host))
}

// LogTarget returns the deployment whose log a job of the server writes.
func (d *Dispatcher) LogTarget(ctx context.Context, serverID uuid.UUID, jobID string) (uuid.UUID, bool, error) {
	id, err := uuid.Parse(jobID)
	if err != nil {
		return uuid.Nil, false, nil
	}
	record, err := d.store.Job(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read job: %w", err)
	}
	if record.Job.ServerID != serverID || record.Deployment == nil {
		return uuid.Nil, false, nil
	}
	return record.Deployment.ID, true, nil
}

// RoutesGeneration is the generation of the routes a server should have.
func (d *Dispatcher) RoutesGeneration(ctx context.Context, serverID uuid.UUID) (int64, error) {
	return d.store.RoutesGeneration(ctx, serverID)
}
