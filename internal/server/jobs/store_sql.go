package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database"
)

const activeJobIndex = "jobs_one_active_per_application"

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ pool *pgxpool.Pool }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using pool.
func NewSQLStore(pool *pgxpool.Pool) *SQLStore { return &SQLStore{pool: pool} }

func (s *SQLStore) q() *dbgen.Queries { return dbgen.New(s.pool) }

// Create implements Store.
func (s *SQLStore) Create(ctx context.Context, c *Creation) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if !c.AnyApplication {
			// Serializes numbering and refuses removed applications.
			row, err := q.LockJobApplication(ctx, c.Job.ApplicationID)
			if err != nil {
				return notFound(err)
			}
			if c.Check != nil {
				err := c.Check(App{ProjectID: row.ProjectID, ServerID: row.ServerID,
					ActiveDeploymentID: row.ActiveDeploymentID, ObservedStatus: row.ObservedStatus})
				if err != nil {
					return err
				}
			}
		}
		if dep := c.Deployment; dep != nil {
			number, err := q.NextDeploymentNumber(ctx, dep.ApplicationID)
			if err != nil {
				return err
			}
			dep.Number = int(number)
			settings, err := json.Marshal(dep.Settings)
			if err != nil {
				return err
			}
			err = q.InsertDeployment(ctx, dbgen.InsertDeploymentParams{
				ID: dep.ID, ApplicationID: dep.ApplicationID, Number: number, Type: dep.Type,
				SourceDeploymentID: dep.SourceID, GitBranch: dep.GitBranch, CommitSha: text(dep.CommitSHA),
				ImageID: text(dep.ImageID), Settings: settings, EnvEnc: dep.EnvEnc,
				ConfigVersion: dep.ConfigVersion, TriggeredBy: dep.TriggeredBy, CreatedAt: dep.CreatedAt,
			})
			if err != nil {
				return err
			}
		}
		j := c.Job
		params := j.Params
		if params == nil {
			params = []byte("{}")
		}
		err := q.InsertJob(ctx, dbgen.InsertJobParams{
			ID: j.ID, ServerID: j.ServerID, ApplicationID: uuid.NullUUID{UUID: j.ApplicationID, Valid: true},
			DeploymentID: j.DeploymentID, Type: string(j.Type), Params: params, NotAfter: j.NotAfter,
			RequestedBy: j.RequestedBy, CreatedAt: j.CreatedAt,
		})
		if database.IsUniqueViolation(err, activeJobIndex) {
			return ErrBusy
		}
		if err != nil {
			return err
		}
		if k := c.Idempotency; k != nil {
			if k.Response, err = c.Answer(*c.Deployment); err != nil {
				return err
			}
			rows, err := q.InsertIdempotencyKey(ctx, dbgen.InsertIdempotencyKeyParams{
				UserID: k.UserID, Key: k.Key, RequestHash: k.RequestHash, ResponseBody: k.Response,
				CreatedAt: j.CreatedAt, Since: c.ExpiredBefore,
			})
			if err != nil {
				return err
			}
			if rows == 0 {
				return ErrDuplicateKey
			}
		}
		return audit.Insert(ctx, tx, c.Events...)
	})
}

// Update implements Store.
func (s *SQLStore) Update(ctx context.Context, jobID uuid.UUID, change func(*Record) (Effects, error)) (Record, error) {
	var record Record
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// Activating writes the application, which a concurrent Create holds
		// while it waits for this job. Locking it first avoids a deadlock.
		if err := q.LockApplicationOfJob(ctx, jobID); err != nil {
			return err
		}
		row, err := q.LockJob(ctx, jobID)
		if err != nil {
			return notFound(err)
		}
		record, err = load(ctx, q, row)
		if err != nil {
			return err
		}
		effects, err := change(&record)
		if err != nil {
			return err
		}
		j := record.Job
		err = q.UpdateJob(ctx, dbgen.UpdateJobParams{
			ID: j.ID, Status: string(j.Status), OfferCount: int32(j.OfferCount), CancelRequestedAt: j.CancelRequestedAt,
			NotAfter: j.NotAfter, ErrorCode: text(j.ErrorCode), ErrorMessage: text(j.ErrorMessage),
			DispatchedAt: j.DispatchedAt, StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
		})
		if err != nil {
			return err
		}
		if dep := record.Deployment; dep != nil {
			settings, err := json.Marshal(dep.Settings)
			if err != nil {
				return err
			}
			err = q.UpdateDeployment(ctx, dbgen.UpdateDeploymentParams{
				ID: dep.ID, Status: dep.Status, Settings: settings, CommitSha: text(dep.CommitSHA),
				ImageID: text(dep.ImageID), ImageRetained: dep.ImageRetained, ErrorCode: text(dep.ErrorCode),
				ErrorMessage: text(dep.ErrorMessage), StartedAt: dep.StartedAt, FinishedAt: dep.FinishedAt,
			})
			if err != nil {
				return err
			}
			if effects.Activate {
				err = q.ActivateDeployment(ctx, dbgen.ActivateDeploymentParams{
					DeploymentID: uuid.NullUUID{UUID: dep.ID, Valid: true}, ApplicationID: dep.ApplicationID,
					Number: int32(dep.Number), Now: time.Now(),
				})
				if err != nil {
					return err
				}
				if err := q.ReleaseOldImages(ctx, dep.ApplicationID); err != nil {
					return err
				}
			}
		}
		if err := apply(ctx, q, j.ApplicationID, effects); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, effects.Events...)
	})
	return record, err
}

func load(ctx context.Context, q *dbgen.Queries, row dbgen.Job) (Record, error) {
	record := Record{Job: fromJob(row)}
	if row.DeploymentID.Valid {
		d, err := q.GetDeploymentRow(ctx, row.DeploymentID.UUID)
		if err != nil {
			return Record{}, err
		}
		dep, err := fromDeployment(d)
		if err != nil {
			return Record{}, err
		}
		record.Deployment = &dep
	}
	return record, nil
}

// apply writes the effects of a job on its application.
func apply(ctx context.Context, q *dbgen.Queries, applicationID uuid.UUID, e Effects) error {
	now := time.Now()
	if e.Observed != "" {
		err := q.SetActionStatus(ctx, dbgen.SetActionStatusParams{ID: applicationID, ObservedStatus: e.Observed, Now: now})
		if err != nil {
			return err
		}
	}
	if e.RemovedVolume.Valid {
		err := q.SoftDeleteVolume(ctx, dbgen.SoftDeleteVolumeParams{ID: e.RemovedVolume.UUID, ApplicationID: applicationID, Now: now})
		if err != nil {
			return err
		}
		if err := q.BumpConfigVersion(ctx, dbgen.BumpConfigVersionParams{ID: applicationID, Now: now}); err != nil {
			return err
		}
		if err := q.SetNotDeployed(ctx, dbgen.SetNotDeployedParams{ID: applicationID, Now: now}); err != nil {
			return err
		}
	}
	if e.RemovedData {
		if err := q.SoftDeleteApplicationVolumes(ctx, dbgen.SoftDeleteApplicationVolumesParams{ApplicationID: applicationID, Now: now}); err != nil {
			return err
		}
	}
	if e.ReleaseImage != "" {
		return q.ReleaseImage(ctx, dbgen.ReleaseImageParams{ApplicationID: applicationID, ImageID: &e.ReleaseImage})
	}
	return nil
}

// Job implements Store.
func (s *SQLStore) Job(ctx context.Context, id uuid.UUID) (Record, error) {
	row, err := s.q().GetJob(ctx, id)
	if err != nil {
		return Record{}, notFound(err)
	}
	return load(ctx, s.q(), row)
}

// DeploymentJob implements Store.
func (s *SQLStore) DeploymentJob(ctx context.Context, deploymentID uuid.UUID) (Job, error) {
	row, err := s.q().GetDeploymentJob(ctx, uuid.NullUUID{UUID: deploymentID, Valid: true})
	if err != nil {
		return Job{}, notFound(err)
	}
	return fromJob(row), nil
}

// ServerJobs implements Store.
func (s *SQLStore) ServerJobs(ctx context.Context, serverID uuid.UUID) ([]Job, error) {
	rows, err := s.q().ListOpenServerJobs(ctx, serverID)
	return fromJobs(rows), err
}

// ApplicationJobs implements Store.
func (s *SQLStore) ApplicationJobs(ctx context.Context, applicationID uuid.UUID) ([]Job, error) {
	rows, err := s.q().ListOpenApplicationJobs(ctx, uuid.NullUUID{UUID: applicationID, Valid: true})
	return fromJobs(rows), err
}

// Expired implements Store.
func (s *SQLStore) Expired(ctx context.Context, now time.Time) ([]uuid.UUID, error) {
	return s.q().ListExpiredJobIDs(ctx, now)
}

// Deployment implements Store.
func (s *SQLStore) Deployment(ctx context.Context, id uuid.UUID) (Info, error) {
	row, err := s.q().GetDeployment(ctx, id)
	if err != nil {
		return Info{}, notFound(err)
	}
	return info(row.Deployment, row.DisplayName, row.ProjectID, row.ServerID, row.ServerStatus)
}

// Deployments implements Store.
func (s *SQLStore) Deployments(ctx context.Context, applicationID, before uuid.UUID, limit int) ([]Info, error) {
	rows, err := s.q().ListDeployments(ctx, dbgen.ListDeploymentsParams{
		ApplicationID: applicationID, BeforeID: uuid.NullUUID{UUID: before, Valid: before != uuid.Nil}, MaxRows: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Info, len(rows))
	for i, row := range rows {
		out[i], err = info(row.Deployment, row.DisplayName, row.ProjectID, row.ServerID, row.ServerStatus)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// App implements Store.
func (s *SQLStore) App(ctx context.Context, applicationID uuid.UUID) (App, error) {
	row, err := s.q().GetApplicationRuntime(ctx, applicationID)
	if err != nil {
		return App{}, notFound(err)
	}
	return App{
		ProjectID: row.ProjectID, ServerID: row.ServerID, ActiveDeploymentID: row.ActiveDeploymentID,
		ObservedStatus: row.ObservedStatus, ServerOnline: row.ServerStatus == "online",
	}, nil
}

// Role implements Store.
func (s *SQLStore) Role(ctx context.Context, projectID, userID uuid.UUID) (string, error) {
	role, err := s.q().GetProjectMemberRole(ctx, dbgen.GetProjectMemberRoleParams{ProjectID: projectID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// Volumes implements Store.
func (s *SQLStore) Volumes(ctx context.Context, applicationID uuid.UUID) ([]Volume, error) {
	rows, err := s.q().ListVolumes(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	out := make([]Volume, len(rows))
	for i, r := range rows {
		out[i] = fromVolume(r.Volume)
		out[i].Deleting = r.Deleting
	}
	return out, nil
}

func fromVolume(v dbgen.Volume) Volume {
	return Volume{ID: v.ID, ApplicationID: v.ApplicationID, Name: v.Name, MountPath: v.MountPath, CreatedAt: v.CreatedAt}
}

// Volume implements Store.
func (s *SQLStore) Volume(ctx context.Context, id uuid.UUID) (Volume, error) {
	row, err := s.q().GetVolume(ctx, id)
	if err != nil {
		return Volume{}, notFound(err)
	}
	return fromVolume(row), nil
}

// CreateVolume implements Store.
func (s *SQLStore) CreateVolume(ctx context.Context, v Volume, events ...audit.Event) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if _, err := q.LockJobApplication(ctx, v.ApplicationID); err != nil {
			return notFound(err)
		}
		err := q.InsertVolume(ctx, dbgen.InsertVolumeParams{
			ID: v.ID, ApplicationID: v.ApplicationID, Name: v.Name, MountPath: v.MountPath, CreatedAt: v.CreatedAt,
		})
		if database.IsUniqueViolation(err, "volumes_name_key") || database.IsUniqueViolation(err, "volumes_path_key") {
			return ErrVolumeExists
		}
		if err != nil {
			return err
		}
		if err := q.BumpConfigVersion(ctx, dbgen.BumpConfigVersionParams{ID: v.ApplicationID, Now: v.CreatedAt}); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, events...)
	})
}

// LastAction implements Store.
func (s *SQLStore) LastAction(ctx context.Context, applicationID uuid.UUID) (Job, error) {
	row, err := s.q().GetLastAction(ctx, uuid.NullUUID{UUID: applicationID, Valid: true})
	if err != nil {
		return Job{}, notFound(err)
	}
	return fromJob(row), nil
}

// RemovalsDue implements Store.
func (s *SQLStore) RemovalsDue(ctx context.Context, before time.Time) ([]Removal, error) {
	rows, err := s.q().ListRemovalsDue(ctx, before)
	if err != nil {
		return nil, err
	}
	out := make([]Removal, len(rows))
	for i, r := range rows {
		out[i] = Removal{ApplicationID: r.ID, ServerID: r.ServerID, Params: r.Params}
	}
	return out, nil
}

// RoutesGeneration implements Store.
func (s *SQLStore) RoutesGeneration(ctx context.Context, serverID uuid.UUID) (int64, error) {
	generation, err := s.q().GetRoutesGeneration(ctx, serverID)
	return generation, notFound(err)
}

// SetObserved implements Store.
func (s *SQLStore) SetObserved(ctx context.Context, serverID, applicationID, deploymentID uuid.UUID, status string, now time.Time) error {
	return s.q().SetObservedStatus(ctx, dbgen.SetObservedStatusParams{
		ID: applicationID, ServerID: serverID, DeploymentID: uuid.NullUUID{UUID: deploymentID, Valid: true},
		ObservedStatus: status, Now: now,
	})
}

// Idempotency implements Store.
func (s *SQLStore) Idempotency(ctx context.Context, userID uuid.UUID, key string, since time.Time) (Idempotency, error) {
	row, err := s.q().GetIdempotencyKey(ctx, dbgen.GetIdempotencyKeyParams{UserID: userID, Key: key, Since: since})
	if err != nil {
		return Idempotency{}, notFound(err)
	}
	return Idempotency{UserID: userID, Key: key, RequestHash: row.RequestHash, Response: row.ResponseBody}, nil
}

// PurgeIdempotency implements Store.
func (s *SQLStore) PurgeIdempotency(ctx context.Context, before time.Time) error {
	return s.q().PurgeIdempotencyKeys(ctx, before)
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func fromJobs(rows []dbgen.Job) []Job {
	out := make([]Job, len(rows))
	for i, r := range rows {
		out[i] = fromJob(r)
	}
	return out
}

func fromJob(r dbgen.Job) Job {
	return Job{
		ID: r.ID, ServerID: r.ServerID, ApplicationID: r.ApplicationID.UUID, DeploymentID: r.DeploymentID,
		Type: Type(r.Type), Status: Status(r.Status), Params: r.Params, OfferCount: int(r.OfferCount),
		CancelRequestedAt: r.CancelRequestedAt, NotAfter: r.NotAfter, ErrorCode: value(r.ErrorCode),
		ErrorMessage: value(r.ErrorMessage), RequestedBy: r.RequestedBy, CreatedAt: r.CreatedAt,
		DispatchedAt: r.DispatchedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

func fromDeployment(d dbgen.Deployment) (Deployment, error) {
	out := Deployment{
		ID: d.ID, ApplicationID: d.ApplicationID, Number: int(d.Number), Type: d.Type, Status: d.Status,
		SourceID: d.SourceDeploymentID, GitBranch: d.GitBranch, CommitSHA: value(d.CommitSha),
		ImageID: value(d.ImageID), ImageRetained: d.ImageRetained, EnvEnc: d.EnvEnc,
		ConfigVersion: d.ConfigVersion, ErrorCode: value(d.ErrorCode), ErrorMessage: value(d.ErrorMessage),
		TriggeredBy: d.TriggeredBy, CreatedAt: d.CreatedAt, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt,
	}
	if err := json.Unmarshal(d.Settings, &out.Settings); err != nil {
		return Deployment{}, fmt.Errorf("read deployment settings: %w", err)
	}
	return out, nil
}

func info(row dbgen.Deployment, name string, project, server uuid.UUID, serverStatus string) (Info, error) {
	d, err := fromDeployment(row)
	return Info{Deployment: d, TriggeredByName: name, ProjectID: project, ServerID: server, ServerOnline: serverStatus == "online"}, err
}
