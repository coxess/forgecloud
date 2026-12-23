// Package servertest provides in-memory stores that follow the same rules as
// the SQL stores, for unit and protocol tests.
package servertest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/coxess/forgecloud/internal/server/audit"
)

// Clock is a settable time source starting at the real current time, so that
// certificates issued with it verify against the system clock.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a Clock set to now.
func NewClock() *Clock { return &Clock{now: time.Now().UTC().Truncate(time.Microsecond)} }

// Now returns the current time of the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// AuditLog collects audit events. It implements audit.Store.
type AuditLog struct {
	mu     sync.Mutex
	events []audit.Event
	err    error
}

var _ audit.Store = (*AuditLog)(nil)

// Fail makes every later write fail with err, which must fail the operation.
func (l *AuditLog) Fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
}

// Insert implements audit.Store.
func (l *AuditLog) Insert(_ context.Context, e audit.Event) error {
	return l.add(e)
}

func (l *AuditLog) add(events ...audit.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.events = append(l.events, events...)
	return nil
}

// Purge implements audit.Store.
func (l *AuditLog) Purge(context.Context, time.Duration) (int64, error) { return 0, nil }

// Events returns a copy of all events.
func (l *AuditLog) Events() []audit.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// Find returns the events with the given action.
func (l *AuditLog) Find(action string) []audit.Event {
	var found []audit.Event
	for _, e := range l.Events() {
		if e.Action == action {
			found = append(found, e)
		}
	}
	return found
}
