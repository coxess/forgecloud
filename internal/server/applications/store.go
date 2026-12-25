package applications

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database"
)

// DB is what the store needs from a connection pool.
type DB interface {
	dbgen.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SQLStore implements Store with PostgreSQL. Changes of one application lock
// its row first.
type SQLStore struct{ db DB }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db DB) *SQLStore { return &SQLStore{db: db} }

func (s *SQLStore) tx(ctx context.Context, fn func(tx pgx.Tx, q *dbgen.Queries) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return fn(tx, dbgen.New(tx)) })
}

// ListApplications implements Store.
func (s *SQLStore) ListApplications(ctx context.Context, projectID, before uuid.UUID, limit int) ([]Application, error) {
	rows, err := dbgen.New(s.db).ListApplications(ctx, dbgen.ListApplicationsParams{
		ProjectID: projectID, BeforeID: nullID(before), MaxRows: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	list := make([]Application, len(rows))
	for i, r := range rows {
		list[i] = fromRow(r.Application)
		list[i].ServerStatus, list[i].ActiveConfigVersion, list[i].HasVolumes = r.ServerStatus, r.ActiveConfigVersion, r.HasVolumes
	}
	return list, nil
}

// GetApplication implements Store.
func (s *SQLStore) GetApplication(ctx context.Context, id uuid.UUID) (Application, error) {
	r, err := dbgen.New(s.db).GetApplication(ctx, id)
	if err != nil {
		return Application{}, notFound(err)
	}
	a := fromRow(r.Application)
	a.ServerStatus, a.ActiveConfigVersion, a.HasVolumes = r.ServerStatus, r.ActiveConfigVersion, r.HasVolumes
	return a, nil
}

func checkCredential(ctx context.Context, q *dbgen.Queries, a Application, host string) error {
	if a.GitCredentialID == uuid.Nil {
		return nil
	}
	stored, err := q.GetGitCredentialHost(ctx, dbgen.GetGitCredentialHostParams{ID: a.GitCredentialID, ProjectID: a.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && stored != host) {
		return ErrCredential
	}
	return err
}

// CreateApplication implements Store.
func (s *SQLStore) CreateApplication(ctx context.Context, a Application, host string, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		_, err := q.LockGrantForApplication(ctx, dbgen.LockGrantForApplicationParams{ProjectID: a.ProjectID, ServerID: a.ServerID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotGranted
		}
		if err != nil {
			return err
		}
		if err := checkCredential(ctx, q, a, host); err != nil {
			return err
		}
		err = q.InsertApplication(ctx, dbgen.InsertApplicationParams{
			ID: a.ID, ProjectID: a.ProjectID, ServerID: a.ServerID, Name: a.Name, Slug: a.Slug,
			GitUrl: a.GitURL, GitBranch: a.GitBranch, GitCredentialID: nullID(a.GitCredentialID),
			ContextDir: a.ContextDir, DockerfilePath: a.DockerfilePath, ContainerPort: int32(a.ContainerPort),
			HealthPath: a.HealthPath, HealthTimeoutSeconds: int32(a.HealthTimeoutSeconds),
			MemoryMb: int32(a.MemoryMB), CpuMillis: int32(a.CPUMillis), CreatedAt: a.CreatedAt,
		})
		if database.IsUniqueViolation(err, "applications_slug_key") {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert application: %w", err)
		}
		return audit.Insert(ctx, tx, event)
	})
}

// UpdateApplication implements Store.
func (s *SQLStore) UpdateApplication(ctx context.Context, id uuid.UUID, now time.Time, change func(*Application) (string, audit.Event, error)) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.LockApplication(ctx, id)
		if err != nil {
			return notFound(err)
		}
		a := fromRow(row)
		host, event, err := change(&a)
		if err != nil {
			return err
		}
		if err := checkCredential(ctx, q, a, host); err != nil {
			return err
		}
		err = q.UpdateApplication(ctx, dbgen.UpdateApplicationParams{
			ID: id, Name: a.Name, GitUrl: a.GitURL, GitBranch: a.GitBranch, GitCredentialID: nullID(a.GitCredentialID),
			ContextDir: a.ContextDir, DockerfilePath: a.DockerfilePath, ContainerPort: int32(a.ContainerPort),
			HealthPath: a.HealthPath, HealthTimeoutSeconds: int32(a.HealthTimeoutSeconds),
			MemoryMb: int32(a.MemoryMB), CpuMillis: int32(a.CPUMillis), ConfigVersion: a.ConfigVersion, Now: now,
		})
		if err != nil {
			return fmt.Errorf("update application: %w", err)
		}
		return audit.Insert(ctx, tx, event)
	})
}

// DeleteApplication implements Store.
func (s *SQLStore) DeleteApplication(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) (volumes []uuid.UUID, hadDomains bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		a, err := q.LockApplication(ctx, id)
		if err != nil {
			return notFound(err)
		}
		jobs, err := q.CountActiveDeployJobs(ctx, id)
		if err != nil {
			return err
		}
		if jobs > 0 {
			return ErrBusy
		}
		if volumes, err = q.ListApplicationVolumeIDs(ctx, id); err != nil {
			return err
		}
		domains, err := q.DeleteApplicationDomains(ctx, id)
		if err != nil {
			return err
		}
		if hadDomains = domains > 0; hadDomains {
			if err := q.BumpRoutesGeneration(ctx, a.ServerID); err != nil {
				return err
			}
		}
		current, err := q.ListEnvVars(ctx, id)
		if err != nil {
			return err
		}
		for _, v := range current {
			if _, err := q.DeleteEnvVar(ctx, dbgen.DeleteEnvVarParams{ApplicationID: id, Key: v.Key}); err != nil {
				return err
			}
		}
		if err := q.SoftDeleteApplication(ctx, dbgen.SoftDeleteApplicationParams{ID: id, Now: now}); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
	return volumes, hadDomains, err
}

// ListEnvVars implements Store.
func (s *SQLStore) ListEnvVars(ctx context.Context, applicationID uuid.UUID) ([]EnvVar, error) {
	return listEnv(ctx, dbgen.New(s.db), applicationID)
}

func listEnv(ctx context.Context, q *dbgen.Queries, applicationID uuid.UUID) ([]EnvVar, error) {
	rows, err := q.ListEnvVars(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	list := make([]EnvVar, len(rows))
	for i, r := range rows {
		list[i] = EnvVar(r)
	}
	return list, nil
}

// ChangeEnvVars implements Store.
func (s *SQLStore) ChangeEnvVars(ctx context.Context, applicationID, userID uuid.UUID, now time.Time, plan func([]EnvVar) ([]EnvVar, []string, audit.Event, error)) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.LockApplication(ctx, applicationID); err != nil {
			return notFound(err)
		}
		current, err := listEnv(ctx, q, applicationID)
		if err != nil {
			return err
		}
		set, unset, event, err := plan(current)
		if err != nil {
			return err
		}
		for _, key := range unset {
			if _, err := q.DeleteEnvVar(ctx, dbgen.DeleteEnvVarParams{ApplicationID: applicationID, Key: key}); err != nil {
				return err
			}
		}
		for _, v := range set {
			err := q.UpsertEnvVar(ctx, dbgen.UpsertEnvVarParams{
				ApplicationID: applicationID, Key: v.Key, ValueEnc: v.ValueEnc, IsSecret: v.IsSecret,
				AvailableAtBuild: v.AvailableAtBuild, UpdatedBy: userID, UpdatedAt: now,
			})
			if err != nil {
				return fmt.Errorf("write variable: %w", err)
			}
		}
		if len(set)+len(unset) > 0 {
			if err := q.BumpConfigVersion(ctx, dbgen.BumpConfigVersionParams{ID: applicationID, Now: now}); err != nil {
				return err
			}
		}
		return audit.Insert(ctx, tx, event)
	})
}

// GitCredential implements Store.
func (s *SQLStore) GitCredential(ctx context.Context, projectID, id uuid.UUID) (SealedCredential, error) {
	r, err := dbgen.New(s.db).GetGitCredentialSecret(ctx, dbgen.GetGitCredentialSecretParams{ID: id, ProjectID: projectID})
	if err != nil {
		return SealedCredential{}, notFound(err)
	}
	return SealedCredential(r), nil
}

func fromRow(r dbgen.Application) Application {
	return Application{
		ID: r.ID, ProjectID: r.ProjectID, ServerID: r.ServerID, Name: r.Name, Slug: r.Slug,
		GitURL: r.GitUrl, GitBranch: r.GitBranch, GitCredentialID: r.GitCredentialID.UUID,
		ContextDir: r.ContextDir, DockerfilePath: r.DockerfilePath, ContainerPort: int(r.ContainerPort),
		HealthPath: r.HealthPath, HealthTimeoutSeconds: int(r.HealthTimeoutSeconds),
		MemoryMB: int(r.MemoryMb), CPUMillis: int(r.CpuMillis),
		ObservedStatus: r.ObservedStatus, ObservedAt: r.ObservedAt, ConfigVersion: r.ConfigVersion,
		ActiveDeploymentID: r.ActiveDeploymentID.UUID, CreatedAt: r.CreatedAt,
	}
}

func nullID(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: id != uuid.Nil} }

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
