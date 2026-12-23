// Package audit writes append-only records of security relevant and state
// changing actions. See docs/05-security/security-architecture.md#audit.
package audit

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/uuid"
)

// ActorType says who acted.
type ActorType string

// Actor types.
const (
	ActorUser   ActorType = "user"
	ActorAgent  ActorType = "agent"
	ActorSystem ActorType = "system"
)

// Outcome says how an action ended.
type Outcome string

// Outcomes.
const (
	Success Outcome = "success"
	Denied  Outcome = "denied"
	Failure Outcome = "failure"
)

// Retention is how long audit events are kept.
const Retention = 365 * 24 * time.Hour

// Event is one audit record. Details must never hold secrets.
type Event struct {
	ID         uuid.UUID
	OccurredAt time.Time
	ActorType  ActorType
	ActorID    uuid.NullUUID
	Action     string
	TargetType string
	TargetID   uuid.NullUUID
	ProjectID  uuid.NullUUID
	Outcome    Outcome
	IP         netip.Addr
	RequestID  string
	Details    map[string]any
}

// RequestInfo identifies the request that caused an action.
type RequestInfo struct {
	ID string
	IP netip.Addr
}

type requestKey struct{}

// WithRequest attaches request information, which New copies into events.
func WithRequest(ctx context.Context, info RequestInfo) context.Context {
	return context.WithValue(ctx, requestKey{}, info)
}

// RequestFrom returns the information attached by WithRequest.
func RequestFrom(ctx context.Context) RequestInfo {
	info, _ := ctx.Value(requestKey{}).(RequestInfo)
	return info
}

// New returns a successful system event about the given action.
func New(ctx context.Context, now time.Time, action, targetType string) Event {
	info := RequestFrom(ctx)
	return Event{
		ID:         uuid.Must(uuid.NewV7()),
		OccurredAt: now.UTC(),
		ActorType:  ActorSystem,
		Action:     action,
		TargetType: targetType,
		Outcome:    Success,
		IP:         info.IP,
		RequestID:  info.ID,
	}
}

// ByUser sets a user as the actor.
func (e Event) ByUser(id uuid.UUID) Event {
	e.ActorType, e.ActorID = ActorUser, nullable(id)
	return e
}

// ByAgent sets the agent of a server as the actor.
func (e Event) ByAgent(serverID uuid.UUID) Event {
	e.ActorType, e.ActorID = ActorAgent, nullable(serverID)
	return e
}

// On sets the target.
func (e Event) On(id uuid.UUID) Event {
	e.TargetID = nullable(id)
	return e
}

// With adds one detail.
func (e Event) With(key string, value any) Event {
	details := make(map[string]any, len(e.Details)+1)
	for k, v := range e.Details {
		details[k] = v
	}
	details[key] = value
	e.Details = details
	return e
}

// As sets the outcome.
func (e Event) As(outcome Outcome) Event {
	e.Outcome = outcome
	return e
}

func nullable(id uuid.UUID) uuid.NullUUID {
	return uuid.NullUUID{UUID: id, Valid: id != uuid.Nil}
}

// Store persists events outside a state change. Changes that need their record
// in the same transaction pass the event to their own store.
type Store interface {
	Insert(ctx context.Context, e Event) error
	Purge(ctx context.Context, olderThan time.Duration) (int64, error)
}

// Recorder writes events and mirrors them to the structured log, which
// operators can ship elsewhere for stronger evidence.
type Recorder struct {
	store Store
	log   *slog.Logger
}

// NewRecorder returns a Recorder.
func NewRecorder(store Store, log *slog.Logger) *Recorder {
	return &Recorder{store: store, log: log}
}

// Record stores an event. A failure must fail the operation being recorded.
func (r *Recorder) Record(ctx context.Context, e Event) error {
	if err := r.store.Insert(ctx, e); err != nil {
		return fmt.Errorf("write audit event %s: %w", e.Action, err)
	}
	r.Committed(ctx, e)
	return nil
}

// Committed mirrors an event that another store wrote in its own transaction.
func (r *Recorder) Committed(ctx context.Context, events ...Event) {
	for _, e := range events {
		attrs := []slog.Attr{
			slog.String("action", e.Action),
			slog.String("outcome", string(e.Outcome)),
			slog.String("actor_type", string(e.ActorType)),
			slog.String("target_type", e.TargetType),
		}
		if e.ActorID.Valid {
			attrs = append(attrs, slog.String("actor_id", e.ActorID.UUID.String()))
		}
		if e.TargetID.Valid {
			attrs = append(attrs, slog.String("target_id", e.TargetID.UUID.String()))
		}
		if e.IP.IsValid() {
			attrs = append(attrs, slog.String("ip", e.IP.String()))
		}
		if e.RequestID != "" {
			attrs = append(attrs, slog.String("request_id", e.RequestID))
		}
		if len(e.Details) > 0 {
			attrs = append(attrs, slog.Any("details", e.Details))
		}
		r.log.LogAttrs(ctx, slog.LevelInfo, "audit", attrs...)
	}
}

// Purge removes events past the retention period.
func (r *Recorder) Purge(ctx context.Context) (int64, error) {
	return r.store.Purge(ctx, Retention)
}
