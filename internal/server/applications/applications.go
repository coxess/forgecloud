// Package applications manages application settings and environment variables.
// The API is in docs/04-api/application-management.md.
package applications

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Application is the saved settings and observed state of an application.
type Application struct {
	ID                   uuid.UUID
	ProjectID            uuid.UUID
	ServerID             uuid.UUID
	Name                 string
	Slug                 string
	GitURL               string
	GitBranch            string
	GitCredentialID      uuid.UUID // Nil for a public repository.
	ContextDir           string
	DockerfilePath       string
	ContainerPort        int
	HealthPath           *string
	HealthTimeoutSeconds int
	MemoryMB             int
	CPUMillis            int
	ObservedStatus       string
	ObservedAt           *time.Time
	ConfigVersion        int64
	ActiveDeploymentID   uuid.UUID
	CreatedAt            time.Time

	// Read with the application, not stored on it.
	ServerStatus        string
	ActiveConfigVersion *int64
	HasVolumes          bool
}

// PendingChanges reports whether saved settings differ from the active
// deployment.
func (a Application) PendingChanges() bool {
	return a.ActiveConfigVersion != nil && *a.ActiveConfigVersion != a.ConfigVersion
}

// Status is the observed status, or unknown while the server cannot report it.
func (a Application) Status() string {
	if a.ObservedStatus != "not_deployed" && a.ServerStatus != "online" {
		return "unknown"
	}
	return a.ObservedStatus
}

// RolloutStrategy follows from whether the application has volumes.
func (a Application) RolloutStrategy() string {
	if a.HasVolumes {
		return "stop_first"
	}
	return "start_first"
}

// EnvVar is a variable as it is stored.
type EnvVar struct {
	Key              string
	ValueEnc         []byte
	IsSecret         bool
	AvailableAtBuild bool
}

// Variable is a decrypted variable, for deployment jobs.
type Variable struct {
	Key              string
	Value            secret.String
	IsSecret         bool
	AvailableAtBuild bool
}

// GitAuth is the credential a fetch of the repository needs.
type GitAuth struct {
	Host     string
	Username string
	Token    secret.String
}

// SealedCredential is a stored credential with its encrypted token.
type SealedCredential struct {
	Host     string
	Username string
	TokenEnc []byte
}

// Removal describes a deleted application, so that an agent can remove it.
type Removal struct {
	ApplicationID uuid.UUID
	ServerID      uuid.UUID
	VolumeIDs     []uuid.UUID
	DeleteVolumes bool
	RequestedBy   uuid.UUID
}

// Store errors.
var (
	ErrNotFound   = errors.New("applications: not found")
	ErrNameTaken  = errors.New("applications: slug taken")
	ErrNotGranted = errors.New("applications: server not granted")
	ErrCredential = errors.New("applications: credential does not fit")
	ErrBusy       = errors.New("applications: deployment in progress")
)

// Store persists applications. Changes write their audit event in the same
// transaction.
type Store interface {
	ListApplications(ctx context.Context, projectID, before uuid.UUID, limit int) ([]Application, error)
	GetApplication(ctx context.Context, id uuid.UUID) (Application, error)
	// CreateApplication returns ErrNotGranted unless the project may use the
	// server, and ErrCredential unless the credential is of the project and for
	// host.
	CreateApplication(ctx context.Context, a Application, host string, event audit.Event) error
	// UpdateApplication applies change to the locked row. change returns the
	// host of the repository, checked like in CreateApplication.
	UpdateApplication(ctx context.Context, id uuid.UUID, now time.Time, change func(*Application) (host string, event audit.Event, err error)) error
	// DeleteApplication marks the application deleted, removes its domains and
	// variables, and returns ErrBusy while it is being deployed.
	DeleteApplication(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) (volumes []uuid.UUID, hadDomains bool, err error)
	ListEnvVars(ctx context.Context, applicationID uuid.UUID) ([]EnvVar, error)
	// ChangeEnvVars locks the application, passes the current variables to plan
	// and writes what it returns.
	ChangeEnvVars(ctx context.Context, applicationID, userID uuid.UUID, now time.Time, plan func([]EnvVar) (set []EnvVar, unset []string, event audit.Event, err error)) error
	// GitCredential returns the credential of a project.
	GitCredential(ctx context.Context, projectID, id uuid.UUID) (SealedCredential, error)
}
