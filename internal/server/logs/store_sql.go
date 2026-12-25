package logs

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
)

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ pool *pgxpool.Pool }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using pool.
func NewSQLStore(pool *pgxpool.Pool) *SQLStore { return &SQLStore{pool: pool} }

// Append implements Store.
func (s *SQLStore) Append(ctx context.Context, id uuid.UUID, lines []Line, limit int64) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		size, err := q.LockDeploymentLog(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || size.LogTruncated {
			return err
		}
		total, truncated := size.LogBytes, false
		for _, l := range lines {
			if total+int64(len(l.Content)) > limit {
				// A line sent again is counted already and truncates nothing.
				stored, err := q.HasDeploymentLog(ctx, dbgen.HasDeploymentLogParams{DeploymentID: id, Seq: l.Seq})
				if err != nil {
					return err
				}
				if stored {
					continue
				}
				truncated = true
				break
			}
			n, err := q.InsertDeploymentLog(ctx, dbgen.InsertDeploymentLogParams{
				DeploymentID: id, Seq: l.Seq, Stream: l.Stream, Phase: l.Phase, LoggedAt: l.LoggedAt, Content: l.Content,
			})
			if err != nil {
				return err
			}
			total += n * int64(len(l.Content))
		}
		return q.SetDeploymentLogSize(ctx, dbgen.SetDeploymentLogSizeParams{ID: id, LogBytes: total, LogTruncated: truncated})
	})
}

// Lines implements Store.
func (s *SQLStore) Lines(ctx context.Context, id uuid.UUID, after int64, limit int) ([]Line, error) {
	rows, err := dbgen.New(s.pool).ListDeploymentLogs(ctx, dbgen.ListDeploymentLogsParams{DeploymentID: id, AfterSeq: after, MaxRows: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]Line, len(rows))
	for i, r := range rows {
		out[i] = Line{Seq: r.Seq, Stream: r.Stream, Phase: r.Phase, LoggedAt: r.LoggedAt, Content: r.Content}
	}
	return out, nil
}

// Truncated implements Store.
func (s *SQLStore) Truncated(ctx context.Context, id uuid.UUID) (bool, error) {
	d, err := dbgen.New(s.pool).GetDeploymentRow(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return d.LogTruncated, err
}
