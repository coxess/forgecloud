package applications

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/projects"
	"github.com/coxess/forgecloud/internal/server/secrets"
)

// Access decides what a user may do in a project.
type Access interface {
	Authorize(ctx context.Context, p authz.Principal, action authz.Action, projectID uuid.UUID) (projects.Project, error)
}

// Config connects the module to others.
type Config struct {
	// Removed, if set, is called after an application was deleted.
	Removed func(context.Context, Removal) error
	// RoutesChanged, if set, is called when a deletion removed domains.
	RoutesChanged func(serverID uuid.UUID)
}

// Service implements the application API.
type Service struct {
	store  Store
	access Access
	box    *secrets.Box
	audit  *audit.Recorder
	log    *slog.Logger
	now    func() time.Time
	config Config
}

// NewService returns a Service.
func NewService(store Store, access Access, box *secrets.Box, recorder *audit.Recorder, log *slog.Logger, now func() time.Time, config Config) *Service {
	return &Service{store: store, access: access, box: box, audit: recorder, log: log, now: now, config: config}
}

var errApplicationNotFound = apperr.New(apperr.NotFound, "Application not found.")

// authorized reads an application and checks the user's role in its project.
func (s *Service) authorized(ctx context.Context, p authz.Principal, action authz.Action, id uuid.UUID) (Application, error) {
	a, err := s.Settings(ctx, id)
	if err != nil {
		return Application{}, err
	}
	if _, err := s.access.Authorize(ctx, p, action, a.ProjectID); err != nil {
		// Outsiders learn nothing about the application.
		if apperr.Is(err, apperr.NotFound) {
			return Application{}, errApplicationNotFound
		}
		return Application{}, err
	}
	return a, nil
}

// List returns a page of the applications of a project, newest first.
func (s *Service) List(ctx context.Context, p authz.Principal, projectID uuid.UUID, limit int, before uuid.UUID) ([]Application, bool, error) {
	if _, err := s.access.Authorize(ctx, p, authz.ProjectRead, projectID); err != nil {
		return nil, false, err
	}
	list, err := s.store.ListApplications(ctx, projectID, before, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("list applications: %w", err)
	}
	if len(list) > limit {
		return list[:limit], true, nil
	}
	return list, false, nil
}

// Get returns one application.
func (s *Service) Get(ctx context.Context, p authz.Principal, id uuid.UUID) (Application, error) {
	return s.authorized(ctx, p, authz.ProjectRead, id)
}

// New describes an application to create. Nil fields take their defaults.
type New struct {
	ServerID        uuid.UUID
	Name, Slug      string
	GitURL          string
	GitBranch       string
	GitCredentialID uuid.UUID
	ContextDir      *string
	DockerfilePath  *string
	ContainerPort   int
	HealthPath      *string
	HealthTimeout   *int
	MemoryMB        *int
	CPUMillis       *int
}

// Create saves a new application.
func (s *Service) Create(ctx context.Context, p authz.Principal, projectID uuid.UUID, in New) (Application, error) {
	if _, err := s.access.Authorize(ctx, p, authz.ResourceWrite, projectID); err != nil {
		return Application{}, err
	}
	a := Application{
		ID: uuid.Must(uuid.NewV7()), ProjectID: projectID, ServerID: in.ServerID, Name: in.Name, Slug: in.Slug,
		GitURL: in.GitURL, GitBranch: in.GitBranch, GitCredentialID: in.GitCredentialID,
		ContextDir: or(in.ContextDir, "."), DockerfilePath: or(in.DockerfilePath, "Dockerfile"),
		ContainerPort: in.ContainerPort, HealthPath: in.HealthPath, HealthTimeoutSeconds: or(in.HealthTimeout, 60),
		MemoryMB: or(in.MemoryMB, 512), CPUMillis: or(in.CPUMillis, 1000), CreatedAt: s.now(),
	}
	host, err := validate(&a)
	if err != nil {
		return Application{}, err
	}
	event := s.event(ctx, p, "application.create", a.ID, projectID).With("name", a.Name)
	if err := s.store.CreateApplication(ctx, a, host, event); err != nil {
		return Application{}, storeError("create application", err)
	}
	s.audit.Committed(ctx, event)
	return s.Settings(ctx, a.ID)
}

func or[T any](v *T, fallback T) T {
	if v == nil {
		return fallback
	}
	return *v
}

// Patch changes only the fields that are set. A pointer to the zero value of
// GitCredentialID or to a nil HealthPath clears it.
type Patch struct {
	Name            *string
	GitURL          *string
	GitBranch       *string
	GitCredentialID *uuid.UUID
	ContextDir      *string
	DockerfilePath  *string
	ContainerPort   *int
	HealthPath      **string
	HealthTimeout   *int
	MemoryMB        *int
	CPUMillis       *int
}

func set[T any](field *T, value *T, name string, changed *[]string) {
	if value != nil {
		*field = *value
		*changed = append(*changed, name)
	}
}

// Update changes settings. They take effect at the next deployment.
func (s *Service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, patch Patch) (Application, error) {
	current, err := s.authorized(ctx, p, authz.ResourceWrite, id)
	if err != nil {
		return Application{}, err
	}
	var event audit.Event
	err = s.store.UpdateApplication(ctx, id, s.now(), func(a *Application) (string, audit.Event, error) {
		var changed []string
		set(&a.GitURL, patch.GitURL, "git_url", &changed)
		set(&a.GitBranch, patch.GitBranch, "git_branch", &changed)
		set(&a.GitCredentialID, patch.GitCredentialID, "git_credential_id", &changed)
		set(&a.ContextDir, patch.ContextDir, "context_dir", &changed)
		set(&a.DockerfilePath, patch.DockerfilePath, "dockerfile_path", &changed)
		set(&a.ContainerPort, patch.ContainerPort, "container_port", &changed)
		set(&a.HealthPath, patch.HealthPath, "health_path", &changed)
		set(&a.HealthTimeoutSeconds, patch.HealthTimeout, "health_timeout_seconds", &changed)
		set(&a.MemoryMB, patch.MemoryMB, "memory_mb", &changed)
		set(&a.CPUMillis, patch.CPUMillis, "cpu_millis", &changed)
		// The name is not part of a deployment, so it leaves no pending change.
		if len(changed) > 0 {
			a.ConfigVersion++
		}
		set(&a.Name, patch.Name, "name", &changed)
		host, err := validate(a)
		if err != nil {
			return "", audit.Event{}, err
		}
		event = s.event(ctx, p, "application.update", id, current.ProjectID).With("fields", changed)
		return host, event, nil
	})
	if err != nil {
		return Application{}, storeError("update application", err)
	}
	s.audit.Committed(ctx, event)
	return s.Settings(ctx, id)
}

// Delete removes an application. Its containers are removed by the agent.
func (s *Service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID, deleteVolumes bool) error {
	a, err := s.authorized(ctx, p, authz.ResourceDelete, id)
	if err != nil {
		return err
	}
	event := s.event(ctx, p, "application.delete", id, a.ProjectID).With("delete_volumes", deleteVolumes)
	volumes, hadDomains, err := s.store.DeleteApplication(ctx, id, s.now(), event)
	if err != nil {
		return storeError("delete application", err)
	}
	s.audit.Committed(ctx, event)
	if hadDomains && s.config.RoutesChanged != nil {
		s.config.RoutesChanged(a.ServerID)
	}
	if s.config.Removed != nil {
		removal := Removal{ApplicationID: id, ServerID: a.ServerID, VolumeIDs: volumes, DeleteVolumes: deleteVolumes, RequestedBy: p.UserID}
		// The deletion is committed, so the request succeeds either way.
		if err := s.config.Removed(context.WithoutCancel(ctx), removal); err != nil {
			s.log.ErrorContext(ctx, "could not queue the removal of an application",
				slog.String("application_id", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

// Settings returns an application without checking permissions, for callers
// that have authorized already.
func (s *Service) Settings(ctx context.Context, id uuid.UUID) (Application, error) {
	a, err := s.store.GetApplication(ctx, id)
	if err != nil {
		return Application{}, storeError("read application", err)
	}
	return a, nil
}

// GitAuth returns the decrypted credential of an application for a deployment
// job, or nil for a public repository. It does not check permissions.
func (s *Service) GitAuth(ctx context.Context, id uuid.UUID) (*GitAuth, error) {
	a, err := s.Settings(ctx, id)
	if err != nil || a.GitCredentialID == uuid.Nil {
		return nil, err
	}
	c, err := s.store.GitCredential(ctx, a.ProjectID, a.GitCredentialID)
	if err != nil {
		return nil, storeError("read git credential", err)
	}
	// A token is never sent to another host than the one it was stored for.
	if host, _, _ := parseGitURL(a.GitURL); host != c.Host {
		return nil, storeError("read git credential", ErrCredential)
	}
	token, err := s.open(c.TokenEnc, projects.TokenAAD(a.GitCredentialID))
	if err != nil {
		return nil, fmt.Errorf("decrypt git token: %w", err)
	}
	return &GitAuth{Host: c.Host, Username: c.Username, Token: token}, nil
}

func (s *Service) event(ctx context.Context, p authz.Principal, action string, id, projectID uuid.UUID) audit.Event {
	e := audit.New(ctx, s.now(), action, "application").ByUser(p.UserID).On(id)
	e.ProjectID = uuid.NullUUID{UUID: projectID, Valid: true}
	return e
}

func storeError(operation string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return errApplicationNotFound
	case errors.Is(err, ErrNameTaken):
		return apperr.New(apperr.AlreadyExists, "An application with this slug already exists in the project.")
	case errors.Is(err, ErrNotGranted):
		return apperr.InvalidField("server_id", "not_granted", "The project may not use this server.")
	case errors.Is(err, ErrCredential):
		return apperr.InvalidField("git_credential_id", "credential_mismatch", "Choose a credential of this project for the host of the repository URL.")
	case errors.Is(err, ErrBusy):
		return apperr.New(apperr.OperationInProgress, "A deployment is in progress.")
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}
