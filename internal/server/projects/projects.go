// Package projects manages projects, the servers they may use and their Git
// credentials. The API is in docs/04-api/application-management.md.
package projects

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
)

// Project is a project as one user sees it.
type Project struct {
	ID        uuid.UUID
	Name      string
	Slug      string
	CreatedBy uuid.UUID
	CreatedAt time.Time
	// Role is the role of the asking user, NotMember if none.
	Role authz.ProjectRole
}

// ProjectServer is a server a project may deploy to.
type ProjectServer struct {
	ID         uuid.UUID
	Name       string
	Status     string
	PublicIPv4 netip.Addr
	PublicIPv6 netip.Addr
}

// Credential is a stored Git token. TokenEnc is set only when it is created and
// is never returned by the store.
type Credential struct {
	ID        uuid.UUID
	ProjectID uuid.UUID
	Name      string
	Host      string
	Username  string
	TokenEnc  []byte
	CreatedBy uuid.UUID
	CreatedAt time.Time
}

// ListFilter selects a page of projects, newest first.
type ListFilter struct {
	UserID uuid.UUID
	// All includes projects the user is not a member of.
	All    bool
	Before uuid.UUID
	Limit  int
}

// Store errors.
var (
	ErrNotFound  = errors.New("projects: not found")
	ErrNameTaken = errors.New("projects: name taken")
	ErrInUse     = errors.New("projects: in use")
)

// Store persists projects. Changes write their audit event in the same
// transaction.
type Store interface {
	ListProjects(ctx context.Context, f ListFilter) ([]Project, error)
	// GetProject returns a project with the role of userID.
	GetProject(ctx context.Context, id, userID uuid.UUID) (Project, error)
	// CreateProject also makes CreatedBy the owner.
	CreateProject(ctx context.Context, p Project, event audit.Event) error
	ListProjectServers(ctx context.Context, projectID uuid.UUID) ([]ProjectServer, error)
	// GrantServer returns ErrNotFound if the server does not exist.
	GrantServer(ctx context.Context, projectID, serverID, by uuid.UUID, event audit.Event) error
	// WithdrawServer returns ErrInUse while applications of the project are on
	// the server.
	WithdrawServer(ctx context.Context, projectID, serverID uuid.UUID, now time.Time, event audit.Event) error
	ListCredentials(ctx context.Context, projectID uuid.UUID) ([]Credential, error)
	CreateCredential(ctx context.Context, c Credential, event audit.Event) error
	// DeleteCredential returns ErrInUse while an application uses it.
	DeleteCredential(ctx context.Context, projectID, id uuid.UUID, event audit.Event) error
}
