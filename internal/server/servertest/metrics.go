package servertest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/telemetry"
)

// Metrics is an in-memory telemetry.Store.
type Metrics struct {
	mu   sync.Mutex
	rows map[uuid.UUID][]telemetry.Sample
	err  error
}

var _ telemetry.Store = (*Metrics)(nil)

// NewMetrics returns an empty store.
func NewMetrics() *Metrics { return &Metrics{rows: map[uuid.UUID][]telemetry.Sample{}} }

// Fail makes every later call fail. Nil restores the store.
func (m *Metrics) Fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

// Rows returns the stored rows of a server.
func (m *Metrics) Rows(id uuid.UUID) []telemetry.Sample {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows[id])
}

// Insert implements telemetry.Store.
func (m *Metrics) Insert(_ context.Context, id uuid.UUID, s telemetry.Sample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if !slices.ContainsFunc(m.rows[id], func(r telemetry.Sample) bool { return r.SampledAt.Equal(s.SampledAt) }) {
		m.rows[id] = append(m.rows[id], s)
		slices.SortFunc(m.rows[id], func(a, b telemetry.Sample) int { return a.SampledAt.Compare(b.SampledAt) })
	}
	return nil
}

// Latest implements telemetry.Store.
func (m *Metrics) Latest(_ context.Context, id uuid.UUID) (telemetry.Sample, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := m.rows[id]
	if m.err != nil || len(rows) == 0 {
		return telemetry.Sample{}, false, m.err
	}
	return rows[len(rows)-1], true, nil
}

// Series implements telemetry.Store. Each bucket holds the mean CPU use and the
// last values of the other fields.
func (m *Metrics) Series(_ context.Context, id uuid.UUID, from, to time.Time, step time.Duration) ([]telemetry.Sample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []telemetry.Sample
	counts := map[time.Time]int{}
	for _, r := range m.rows[id] {
		if r.SampledAt.Before(from) || r.SampledAt.After(to) {
			continue
		}
		bucket := time.Unix(r.SampledAt.Unix()/int64(step/time.Second)*int64(step/time.Second), 0).UTC()
		counts[bucket]++
		if n := len(out); n > 0 && out[n-1].SampledAt.Equal(bucket) {
			mean := out[n-1].CPUPercent + (r.CPUPercent-out[n-1].CPUPercent)/float64(counts[bucket])
			out[n-1] = r
			out[n-1].SampledAt, out[n-1].CPUPercent = bucket, mean
			continue
		}
		r.SampledAt = bucket
		out = append(out, r)
	}
	return out, m.err
}

// Purge implements telemetry.Store.
func (m *Metrics) Purge(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, rows := range m.rows {
		m.rows[id] = slices.DeleteFunc(rows, func(r telemetry.Sample) bool { return r.SampledAt.Before(before) })
	}
	return m.err
}

// Connections records streams that services asked to close.
type Connections struct {
	mu     sync.Mutex
	closed map[uuid.UUID][]error
}

// Disconnect implements servers.Connections.
func (c *Connections) Disconnect(serverID uuid.UUID, reason error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed == nil {
		c.closed = map[uuid.UUID][]error{}
	}
	c.closed[serverID] = append(c.closed[serverID], reason)
}

// Closed returns the reasons given for a server.
func (c *Connections) Closed(serverID uuid.UUID) []error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.closed[serverID])
}
