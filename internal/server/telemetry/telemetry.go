// Package telemetry keeps server metrics: the latest sample in memory and one
// row per minute in PostgreSQL for seven days.
package telemetry

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	// Retention is how long minute rows are kept.
	Retention = 7 * 24 * time.Hour
	// Resolution is the spacing of stored rows.
	Resolution = time.Minute
)

// Sample is the resource use of a server at one moment.
type Sample struct {
	SampledAt        time.Time
	CPUPercent       float64
	MemoryUsedBytes  int64
	MemoryTotalBytes int64
	DiskUsedBytes    int64
	DiskTotalBytes   int64
}

// Store persists samples.
type Store interface {
	// Insert stores a row. A second row for the same time is ignored.
	Insert(ctx context.Context, serverID uuid.UUID, s Sample) error
	// Latest returns the newest row, if any.
	Latest(ctx context.Context, serverID uuid.UUID) (Sample, bool, error)
	// Series averages rows between from and to into buckets of step, oldest first.
	Series(ctx context.Context, serverID uuid.UUID, from, to time.Time, step time.Duration) ([]Sample, error)
	Purge(ctx context.Context, before time.Time) error
}

// Service records and serves samples.
type Service struct {
	store Store
	now   func() time.Time

	mu     sync.Mutex
	latest map[uuid.UUID]Sample
	// written is the minute of the last row stored for each server.
	written map[uuid.UUID]time.Time
}

// NewService returns a Service.
func NewService(store Store, now func() time.Time) *Service {
	return &Service{store: store, now: now, latest: map[uuid.UUID]Sample{}, written: map[uuid.UUID]time.Time{}}
}

// Record remembers a sample and stores the first one of each minute. Values
// outside their range are clamped, since they come from another machine.
func (s *Service) Record(ctx context.Context, serverID uuid.UUID, sample Sample) error {
	sample = clamp(sample)
	minute := sample.SampledAt.Truncate(Resolution)

	s.mu.Lock()
	s.latest[serverID] = sample
	store := !s.written[serverID].Equal(minute)
	s.written[serverID] = minute
	s.mu.Unlock()
	if !store {
		return nil
	}

	row := sample
	row.SampledAt = minute
	if err := s.store.Insert(ctx, serverID, row); err != nil {
		s.mu.Lock()
		delete(s.written, serverID) // try again with the next sample
		s.mu.Unlock()
		return fmt.Errorf("store metric sample: %w", err)
	}
	return nil
}

// Latest returns the newest sample, or nil. It is served from memory. The
// database is read only for servers not heard from since the process started.
func (s *Service) Latest(ctx context.Context, serverID uuid.UUID) (*Sample, error) {
	s.mu.Lock()
	sample, ok := s.latest[serverID]
	s.mu.Unlock()
	if ok {
		return &sample, nil
	}
	sample, ok, err := s.store.Latest(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("read latest metric sample: %w", err)
	}
	if !ok {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if newer, ok := s.latest[serverID]; ok {
		return &newer, nil
	}
	s.latest[serverID] = sample
	return &sample, nil
}

// Series returns history averaged into buckets of step, oldest first.
func (s *Service) Series(ctx context.Context, serverID uuid.UUID, from, to time.Time, step time.Duration) ([]Sample, error) {
	samples, err := s.store.Series(ctx, serverID, from, to, step)
	if err != nil {
		return nil, fmt.Errorf("read metric history: %w", err)
	}
	return samples, nil
}

// Forget drops what is held in memory for a removed server.
func (s *Service) Forget(serverID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.latest, serverID)
	delete(s.written, serverID)
}

// Purge removes rows past the retention period.
func (s *Service) Purge(ctx context.Context) error {
	if err := s.store.Purge(ctx, s.now().Add(-Retention)); err != nil {
		return fmt.Errorf("purge metric samples: %w", err)
	}
	return nil
}

func clamp(s Sample) Sample {
	if math.IsNaN(s.CPUPercent) || s.CPUPercent < 0 {
		s.CPUPercent = 0
	}
	s.CPUPercent = min(s.CPUPercent, 100)
	for _, v := range []*int64{&s.MemoryUsedBytes, &s.MemoryTotalBytes, &s.DiskUsedBytes, &s.DiskTotalBytes} {
		*v = max(*v, 0)
	}
	return s
}
