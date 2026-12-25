// Package jobs is the durable job queue with its deployment state changes, the
// offers to agents and the reconciliation with them. See
// docs/02-architecture/agent-protocol.md and deployment-engine.md.
package jobs

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
)

// Deadlines and retries of docs/03-database/schema-design.md.
const (
	DeployQueueDeadline = time.Hour
	DeployRunDeadline   = 45 * time.Minute
	LightDeadline       = 5 * time.Minute
	// MaxOffers is how often an unanswered job is offered.
	MaxOffers = 3
	// ReofferAfter is how long an offer may stay unanswered.
	ReofferAfter = 30 * time.Second
	// SweepInterval is how often deadlines are checked.
	SweepInterval = 15 * time.Second
)

// Type is the operation of a job.
type Type string

// Job types.
const (
	Deploy            Type = "deploy"
	Start             Type = "start"
	Stop              Type = "stop"
	Restart           Type = "restart"
	RemoveApplication Type = "remove_application"
	RemoveVolume      Type = "remove_volume"
)

// Status is the state of a job.
type Status string

// Job states.
const (
	Pending    Status = "pending"
	Dispatched Status = "dispatched"
	Running    Status = "running"
	Succeeded  Status = "succeeded"
	Failed     Status = "failed"
	Cancelled  Status = "cancelled"
)

// Open reports whether the job may still change.
func (s Status) Open() bool { return s == Pending || s == Dispatched || s == Running }

// Deployment states.
const (
	Queued    = "queued"
	Preparing = "preparing"
	Building  = "building"
	Starting  = "starting"
	Verifying = "verifying"
	Routing   = "routing"
	// Succeeded, Failed and Cancelled are spelled like the job states.
)

// Deployment types.
const (
	Build    = "build"
	Redeploy = "redeploy"
	Rollback = "rollback"
)

// Failure codes decided by the Control Plane, and those of agents it acts on.
const (
	CodeDeadline = "deadline_exceeded"
	CodeLost     = "job_lost"
	CodeNoImage  = "image_not_available"
)

// Observed statuses of an application.
const (
	StatusNotDeployed = "not_deployed"
	StatusRunning     = "running"
	StatusStopped     = "stopped"
)

var phaseRank = map[string]int{Queued: 0, Preparing: 1, Building: 2, Starting: 3, Verifying: 4, Routing: 5}

// Cancellable reports whether a deployment in this state may still be
// cancelled. The switch of traffic cannot be taken back.
func Cancellable(status string) bool {
	rank, running := phaseRank[status]
	return running && rank < phaseRank[Routing]
}

// Job is a queued operation for one server.
type Job struct {
	ID                uuid.UUID
	ServerID          uuid.UUID
	ApplicationID     uuid.UUID
	DeploymentID      uuid.NullUUID
	Type              Type
	Status            Status
	Params            []byte
	OfferCount        int
	CancelRequestedAt *time.Time
	NotAfter          time.Time
	ErrorCode         string
	ErrorMessage      string
	RequestedBy       uuid.NullUUID
	CreatedAt         time.Time
	DispatchedAt      *time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
}

// Settings is the plain snapshot of an application kept with a deployment. It
// holds no secret.
type Settings struct {
	ProjectID      uuid.UUID `json:"project_id"`
	Slug           string    `json:"slug"`
	GitURL         string    `json:"git_url"`
	GitBranch      string    `json:"git_branch"`
	ContextDir     string    `json:"context_dir"`
	DockerfilePath string    `json:"dockerfile_path"`
	ContainerPort  int       `json:"container_port"`
	HealthPath     string    `json:"health_path,omitempty"`
	HealthTimeout  int       `json:"health_timeout_seconds"`
	MemoryMB       int       `json:"memory_mb"`
	CPUMillis      int       `json:"cpu_millis"`
	// FailedPhase is the state a failed deployment was in.
	FailedPhase string `json:"failed_phase,omitempty"`
}

// EnvVar is one variable of the encrypted snapshot of a deployment.
type EnvVar struct {
	Key              string `json:"k"`
	Value            string `json:"v"`
	AvailableAtBuild bool   `json:"b,omitempty"`
}

// EnvAAD binds the variable snapshot to its deployment.
const (
	EnvAADTable  = "deployments"
	EnvAADColumn = "env_enc"
)

// Deployment is one stored deployment.
type Deployment struct {
	ID            uuid.UUID
	ApplicationID uuid.UUID
	Number        int
	Type          string
	Status        string
	SourceID      uuid.NullUUID
	GitBranch     string
	CommitSHA     string
	ImageID       string
	ImageRetained bool
	Settings      Settings
	EnvEnc        []byte
	ConfigVersion int64
	ErrorCode     string
	ErrorMessage  string
	TriggeredBy   uuid.UUID
	CreatedAt     time.Time
	StartedAt     *time.Time
	FinishedAt    *time.Time
}

// Info is a deployment with what is shown beside it.
type Info struct {
	Deployment
	TriggeredByName string
	ProjectID       uuid.UUID
	ServerID        uuid.UUID
	ServerOnline    bool
}

// App is where an application runs.
type App struct {
	ProjectID          uuid.UUID
	ServerID           uuid.UUID
	ActiveDeploymentID uuid.NullUUID
	ObservedStatus     string
	ServerOnline       bool
}

// Volume is mounted into the containers of an application.
type Volume struct {
	ID            uuid.UUID
	ApplicationID uuid.UUID
	Name          string
	MountPath     string
	CreatedAt     time.Time
	// Deleting is set while a job removes it.
	Deleting bool
}

// Removal is a removed application its server has not confirmed yet.
type Removal struct {
	ApplicationID uuid.UUID
	ServerID      uuid.UUID
	Params        []byte
}

// Record is a job with the deployment it carries out, if any.
type Record struct {
	Job        Job
	Deployment *Deployment
}

// Effects are written together with a changed record.
type Effects struct {
	// Activate makes the deployment the active one of its application, unless a
	// newer one already is, and releases images that are no longer kept.
	Activate bool
	// Observed, if set, is the status a lifecycle action left the application in.
	Observed string
	// RemovedVolumes are gone from the server. The application then has no
	// container.
	RemovedVolume uuid.NullUUID
	// RemovedData marks every volume of a removed application as gone.
	RemovedData bool
	// ReleaseImage, if set, is an image the server no longer has.
	ReleaseImage string
	Events       []audit.Event
}

// Idempotency remembers the answer to a creating request.
type Idempotency struct {
	UserID      uuid.UUID
	Key         string
	RequestHash []byte
	Response    []byte
}

// Creation is a new job, with its deployment when it is one.
type Creation struct {
	Job        Job
	Deployment *Deployment
	// Idempotency is stored with the job. Answer fills its response once the
	// deployment has a number.
	Idempotency *Idempotency
	Answer      func(Deployment) ([]byte, error)
	// ExpiredBefore is when stored keys stop counting.
	ExpiredBefore time.Time
	// AnyApplication allows a job for a removed application.
	AnyApplication bool
	// Check, if set, sees the locked application and can refuse the job. It is
	// not called with AnyApplication.
	Check  func(App) error
	Events []audit.Event
}

// Errors returned by a Store.
var (
	ErrNotFound     = errors.New("jobs: not found")
	ErrBusy         = errors.New("jobs: the application already has an active job")
	ErrDuplicateKey = errors.New("jobs: idempotency key already used")
	ErrVolumeExists = errors.New("jobs: volume name or path taken")
)

// Store persists jobs and deployments.
type Store interface {
	// Create numbers the deployment and stores everything in one transaction.
	Create(ctx context.Context, c *Creation) error
	// Update locks the job, lets change modify the record and stores it. An
	// error from change stores nothing.
	Update(ctx context.Context, jobID uuid.UUID, change func(*Record) (Effects, error)) (Record, error)
	Job(ctx context.Context, id uuid.UUID) (Record, error)
	DeploymentJob(ctx context.Context, deploymentID uuid.UUID) (Job, error)
	ServerJobs(ctx context.Context, serverID uuid.UUID) ([]Job, error)
	ApplicationJobs(ctx context.Context, applicationID uuid.UUID) ([]Job, error)
	Expired(ctx context.Context, now time.Time) ([]uuid.UUID, error)

	Deployment(ctx context.Context, id uuid.UUID) (Info, error)
	// Deployments lists newest first, older than before unless it is nil.
	Deployments(ctx context.Context, applicationID, before uuid.UUID, limit int) ([]Info, error)
	App(ctx context.Context, applicationID uuid.UUID) (App, error)
	// Role is the project role of a user, empty for none.
	Role(ctx context.Context, projectID, userID uuid.UUID) (string, error)
	Volumes(ctx context.Context, applicationID uuid.UUID) ([]Volume, error)
	Volume(ctx context.Context, id uuid.UUID) (Volume, error)
	// CreateVolume stores a volume and marks the application as changed. It
	// returns ErrVolumeExists for a used name or path.
	CreateVolume(ctx context.Context, v Volume, events ...audit.Event) error
	// LastAction is the latest start, stop, restart or volume removal.
	LastAction(ctx context.Context, applicationID uuid.UUID) (Job, error)
	// RemovalsDue lists removals to repeat, leaving out those that ended or
	// were requested after before.
	RemovalsDue(ctx context.Context, before time.Time) ([]Removal, error)
	RoutesGeneration(ctx context.Context, serverID uuid.UUID) (int64, error)
	// SetObserved records the status of the active container of an application.
	SetObserved(ctx context.Context, serverID, applicationID, deploymentID uuid.UUID, status string, now time.Time) error

	Idempotency(ctx context.Context, userID uuid.UUID, key string, since time.Time) (Idempotency, error)
	PurgeIdempotency(ctx context.Context, before time.Time) error
}
