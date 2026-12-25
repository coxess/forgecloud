package projects

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/database"
)

// DB is what the store needs from a connection pool.
type DB interface {
	dbgen.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ db DB }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db DB) *SQLStore { return &SQLStore{db: db} }

// tx runs fn and writes the event in one transaction.
func (s *SQLStore) tx(ctx context.Context, event audit.Event, fn func(q *dbgen.Queries) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := fn(dbgen.New(tx)); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

// ListProjects implements Store.
func (s *SQLStore) ListProjects(ctx context.Context, f ListFilter) ([]Project, error) {
	rows, err := dbgen.New(s.db).ListProjects(ctx, dbgen.ListProjectsParams{
		UserID: f.UserID, AllProjects: f.All, MaxRows: int32(f.Limit),
		BeforeID: uuid.NullUUID{UUID: f.Before, Valid: f.Before != uuid.Nil},
	})
	if err != nil {
		return nil, err
	}
	list := make([]Project, len(rows))
	for i, r := range rows {
		list[i] = Project{ID: r.ID, Name: r.Name, Slug: r.Slug, CreatedAt: r.CreatedAt, Role: authz.ProjectRole(r.Role)}
	}
	return list, nil
}

// GetProject implements Store.
func (s *SQLStore) GetProject(ctx context.Context, id, userID uuid.UUID) (Project, error) {
	r, err := dbgen.New(s.db).GetProject(ctx, dbgen.GetProjectParams{ID: id, UserID: userID})
	if err != nil {
		return Project{}, notFound(err)
	}
	return Project{ID: r.ID, Name: r.Name, Slug: r.Slug, CreatedAt: r.CreatedAt, Role: authz.ProjectRole(r.Role)}, nil
}

// CreateProject implements Store.
func (s *SQLStore) CreateProject(ctx context.Context, p Project, event audit.Event) error {
	return s.tx(ctx, event, func(q *dbgen.Queries) error {
		err := q.InsertProject(ctx, dbgen.InsertProjectParams{ID: p.ID, Name: p.Name, Slug: p.Slug, CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt})
		if database.IsUniqueViolation(err, "projects_slug_key") {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert project: %w", err)
		}
		return q.InsertProjectOwner(ctx, dbgen.InsertProjectOwnerParams{ProjectID: p.ID, UserID: p.CreatedBy})
	})
}

// ListProjectServers implements Store.
func (s *SQLStore) ListProjectServers(ctx context.Context, projectID uuid.UUID) ([]ProjectServer, error) {
	rows, err := dbgen.New(s.db).ListProjectServers(ctx, projectID)
	if err != nil {
		return nil, err
	}
	list := make([]ProjectServer, len(rows))
	for i, r := range rows {
		list[i] = ProjectServer{ID: r.ID, Name: r.Name, Status: r.Status, PublicIPv4: addr(r.PublicIpv4), PublicIPv6: addr(r.PublicIpv6)}
	}
	return list, nil
}

// GrantServer implements Store.
func (s *SQLStore) GrantServer(ctx context.Context, projectID, serverID, by uuid.UUID, event audit.Event) error {
	return s.tx(ctx, event, func(q *dbgen.Queries) error {
		if _, err := q.LockLiveServer(ctx, serverID); err != nil {
			return notFound(err)
		}
		return q.UpsertProjectServer(ctx, dbgen.UpsertProjectServerParams{ProjectID: projectID, ServerID: serverID, GrantedBy: by})
	})
}

// WithdrawServer implements Store.
func (s *SQLStore) WithdrawServer(ctx context.Context, projectID, serverID uuid.UUID, now time.Time, event audit.Event) error {
	return s.tx(ctx, event, func(q *dbgen.Queries) error {
		if _, err := q.LockProjectServer(ctx, dbgen.LockProjectServerParams{ProjectID: projectID, ServerID: serverID}); err != nil {
			return notFound(err)
		}
		n, err := q.CountProjectApplicationsOnServer(ctx, dbgen.CountProjectApplicationsOnServerParams{ProjectID: projectID, ServerID: serverID})
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrInUse
		}
		return q.RevokeProjectServer(ctx, dbgen.RevokeProjectServerParams{ProjectID: projectID, ServerID: serverID, Now: now})
	})
}

// ListCredentials implements Store.
func (s *SQLStore) ListCredentials(ctx context.Context, projectID uuid.UUID) ([]Credential, error) {
	rows, err := dbgen.New(s.db).ListGitCredentials(ctx, projectID)
	if err != nil {
		return nil, err
	}
	list := make([]Credential, len(rows))
	for i, r := range rows {
		list[i] = Credential{ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Host: r.Host, Username: r.Username, CreatedAt: r.CreatedAt}
	}
	return list, nil
}

// CreateCredential implements Store.
func (s *SQLStore) CreateCredential(ctx context.Context, c Credential, event audit.Event) error {
	return s.tx(ctx, event, func(q *dbgen.Queries) error {
		err := q.InsertGitCredential(ctx, dbgen.InsertGitCredentialParams{
			ID: c.ID, ProjectID: c.ProjectID, Name: c.Name, Host: c.Host, Username: c.Username,
			TokenEnc: c.TokenEnc, CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt,
		})
		if database.IsUniqueViolation(err, "git_credentials_project_id_name_key") {
			return ErrNameTaken
		}
		return err
	})
}

// DeleteCredential implements Store.
func (s *SQLStore) DeleteCredential(ctx context.Context, projectID, id uuid.UUID, event audit.Event) error {
	return s.tx(ctx, event, func(q *dbgen.Queries) error {
		if _, err := q.LockGitCredential(ctx, dbgen.LockGitCredentialParams{ID: id, ProjectID: projectID}); err != nil {
			return notFound(err)
		}
		n, err := q.CountGitCredentialUses(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrInUse
		}
		return q.DeleteGitCredential(ctx, dbgen.DeleteGitCredentialParams{ID: id, ProjectID: projectID})
	})
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func addr(a *netip.Addr) netip.Addr {
	if a == nil {
		return netip.Addr{}
	}
	return *a
}
