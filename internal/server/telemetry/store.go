package telemetry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
)

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ db dbgen.DBTX }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db dbgen.DBTX) *SQLStore { return &SQLStore{db: db} }

// Insert implements Store.
func (s *SQLStore) Insert(ctx context.Context, serverID uuid.UUID, sample Sample) error {
	return dbgen.New(s.db).InsertServerSample(ctx, dbgen.InsertServerSampleParams{
		ServerID:         serverID,
		SampledAt:        sample.SampledAt,
		CpuPercent:       float32(sample.CPUPercent),
		MemoryUsedBytes:  sample.MemoryUsedBytes,
		MemoryTotalBytes: sample.MemoryTotalBytes,
		DiskUsedBytes:    sample.DiskUsedBytes,
		DiskTotalBytes:   sample.DiskTotalBytes,
	})
}

// Latest implements Store.
func (s *SQLStore) Latest(ctx context.Context, serverID uuid.UUID) (Sample, bool, error) {
	row, err := dbgen.New(s.db).LatestServerSample(ctx, serverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Sample{}, false, nil
	}
	if err != nil {
		return Sample{}, false, err
	}
	return Sample{
		SampledAt:        row.SampledAt,
		CPUPercent:       float64(row.CpuPercent),
		MemoryUsedBytes:  row.MemoryUsedBytes,
		MemoryTotalBytes: row.MemoryTotalBytes,
		DiskUsedBytes:    row.DiskUsedBytes,
		DiskTotalBytes:   row.DiskTotalBytes,
	}, true, nil
}

// Series implements Store.
func (s *SQLStore) Series(ctx context.Context, serverID uuid.UUID, from, to time.Time, step time.Duration) ([]Sample, error) {
	rows, err := dbgen.New(s.db).ServerSeries(ctx, dbgen.ServerSeriesParams{
		ServerID:    serverID,
		FromTime:    from,
		ToTime:      to,
		StepSeconds: int64(step / time.Second),
	})
	if err != nil {
		return nil, err
	}
	samples := make([]Sample, len(rows))
	for i, row := range rows {
		samples[i] = Sample{
			SampledAt:        row.Bucket,
			CPUPercent:       row.CpuPercent,
			MemoryUsedBytes:  row.MemoryUsedBytes,
			MemoryTotalBytes: row.MemoryTotalBytes,
			DiskUsedBytes:    row.DiskUsedBytes,
			DiskTotalBytes:   row.DiskTotalBytes,
		}
	}
	return samples, nil
}

// Purge implements Store.
func (s *SQLStore) Purge(ctx context.Context, before time.Time) error {
	q := dbgen.New(s.db)
	if _, err := q.DeleteServerSamplesBefore(ctx, before); err != nil {
		return fmt.Errorf("delete server samples: %w", err)
	}
	if _, err := q.DeleteApplicationSamplesBefore(ctx, before); err != nil {
		return fmt.Errorf("delete application samples: %w", err)
	}
	return nil
}
