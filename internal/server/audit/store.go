package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
)

// Insert writes an event with db, which may be a transaction, so that a state
// change and its record commit together.
func Insert(ctx context.Context, db dbgen.DBTX, events ...Event) error {
	q := dbgen.New(db)
	for _, e := range events {
		details := []byte("{}")
		if len(e.Details) > 0 {
			encoded, err := json.Marshal(e.Details)
			if err != nil {
				return fmt.Errorf("encode audit details: %w", err)
			}
			details = encoded
		}
		var ip *netip.Addr
		if e.IP.IsValid() {
			ip = &e.IP
		}
		var requestID *string
		if e.RequestID != "" {
			requestID = &e.RequestID
		}
		err := q.InsertAuditEvent(ctx, dbgen.InsertAuditEventParams{
			ID:         e.ID,
			OccurredAt: e.OccurredAt,
			ActorType:  string(e.ActorType),
			ActorID:    e.ActorID,
			Action:     e.Action,
			TargetType: e.TargetType,
			TargetID:   e.TargetID,
			ProjectID:  e.ProjectID,
			Outcome:    string(e.Outcome),
			Ip:         ip,
			RequestID:  requestID,
			Details:    details,
		})
		if err != nil {
			return fmt.Errorf("insert audit event: %w", err)
		}
	}
	return nil
}

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ db dbgen.DBTX }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db dbgen.DBTX) *SQLStore { return &SQLStore{db: db} }

// Insert implements Store.
func (s *SQLStore) Insert(ctx context.Context, e Event) error {
	return Insert(ctx, s.db, e)
}

// Purge implements Store. The database function refuses ages under 365 days.
func (s *SQLStore) Purge(ctx context.Context, olderThan time.Duration) (int64, error) {
	days := int32(olderThan / (24 * time.Hour))
	return dbgen.New(s.db).PurgeAuditEvents(ctx, pgtype.Interval{Days: days, Valid: true})
}
