package audit_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
)

type storedEvent struct {
	OccurredAt time.Time
	ActorType  string
	ActorID    uuid.NullUUID
	Action     string
	TargetType string
	TargetID   uuid.NullUUID
	ProjectID  uuid.NullUUID
	Outcome    string
	IP         *string
	RequestID  *string
	Details    map[string]any
}

func readEvent(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) storedEvent {
	t.Helper()
	var e storedEvent
	var details []byte
	err := pool.QueryRow(t.Context(), `SELECT occurred_at, actor_type, actor_id, action, target_type, target_id,
		project_id, outcome, host(ip), request_id, details FROM audit_events WHERE id = $1`, id).
		Scan(&e.OccurredAt, &e.ActorType, &e.ActorID, &e.Action, &e.TargetType, &e.TargetID,
			&e.ProjectID, &e.Outcome, &e.IP, &e.RequestID, &details)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(details, &e.Details); err != nil {
		t.Fatal(err)
	}
	return e
}

func countEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func valid(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }

func TestSQLInsertStoresEveryField(t *testing.T) {
	pool := dbtest.New(t)
	store := audit.NewSQLStore(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	// The zone of a link local address is not part of an inet value.
	ctx := audit.WithRequest(t.Context(), audit.RequestInfo{ID: "req_abc", IP: netip.MustParseAddr("fe80::1%eth0")})
	user, server, project := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())

	full := audit.New(ctx, now, "server.update", "server").ByUser(user).On(server).
		With("fields", []string{"name"}).With("name", "fra-1").As(audit.Denied)
	full.ProjectID = valid(project)
	if err := store.Insert(ctx, full); err != nil {
		t.Fatal(err)
	}
	got := readEvent(t, pool, full.ID)
	if !got.OccurredAt.Equal(now) || got.ActorType != "user" || got.ActorID != valid(user) || got.Action != "server.update" ||
		got.TargetType != "server" || got.TargetID != valid(server) || got.ProjectID != valid(project) || got.Outcome != "denied" {
		t.Errorf("stored %+v", got)
	}
	if got.IP == nil || *got.IP != "fe80::1" || got.RequestID == nil || *got.RequestID != "req_abc" {
		t.Errorf("ip %v request %v", got.IP, got.RequestID)
	}
	if want := map[string]any{"fields": []any{"name"}, "name": "fra-1"}; !reflect.DeepEqual(got.Details, want) {
		t.Errorf("details %v", got.Details)
	}

	minimal := audit.New(t.Context(), now, "server.sweep", "server")
	if err := store.Insert(t.Context(), minimal); err != nil {
		t.Fatal(err)
	}
	got = readEvent(t, pool, minimal.ID)
	if got.ActorType != "system" || got.ActorID.Valid || got.TargetID.Valid || got.ProjectID.Valid || got.Outcome != "success" ||
		got.IP != nil || got.RequestID != nil || len(got.Details) != 0 || got.Details == nil {
		t.Errorf("stored %+v", got)
	}

	agent := audit.New(t.Context(), now, "server.enroll", "server").ByAgent(server).As(audit.Failure)
	if err := store.Insert(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if got := readEvent(t, pool, agent.ID); got.ActorType != "agent" || got.ActorID != valid(server) || got.Outcome != "failure" {
		t.Errorf("agent event %+v", got)
	}
}

func TestSQLInsertRefusesUnknownValues(t *testing.T) {
	pool := dbtest.New(t)
	store := audit.NewSQLStore(pool)
	event := audit.New(t.Context(), time.Now(), "test.event", "server")
	if err := store.Insert(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if err := store.Insert(t.Context(), event); sqlState(err) != "23505" {
		t.Errorf("the same event twice: %v", err)
	}
	outcome := audit.New(t.Context(), time.Now(), "test.event", "server")
	outcome.Outcome = "maybe"
	actor := audit.New(t.Context(), time.Now(), "test.event", "server")
	actor.ActorType = "robot"
	for _, e := range []audit.Event{outcome, actor} {
		if err := store.Insert(t.Context(), e); sqlState(err) != "23514" {
			t.Errorf("%s %s: %v", e.ActorType, e.Outcome, err)
		}
	}
	if n := countEvents(t, pool); n != 1 {
		t.Errorf("%d events, want 1", n)
	}
}

func TestSQLInsertJoinsTheCallersTransaction(t *testing.T) {
	pool := dbtest.New(t)
	ctx := t.Context()
	event := func() audit.Event { return audit.New(ctx, time.Now(), "test.event", "server") }
	insert := func(commit bool, events ...audit.Event) error {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := audit.Insert(ctx, tx, events...); err != nil {
			return err
		}
		if commit {
			return tx.Commit(ctx)
		}
		return nil
	}

	if err := insert(false, event(), event()); err != nil {
		t.Fatal(err)
	}
	rejected := event()
	rejected.Outcome = "maybe"
	if err := insert(true, event(), rejected); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if n := countEvents(t, pool); n != 0 {
		t.Fatalf("%d events survived a rollback", n)
	}
	if err := insert(true, event(), event()); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, pool); n != 2 {
		t.Fatalf("%d events, want 2", n)
	}
}

func TestSQLPurgeKeepsAtLeast365Days(t *testing.T) {
	pool := dbtest.New(t)
	store := audit.NewSQLStore(pool)
	ctx := t.Context()
	ids := map[int]uuid.UUID{}
	for _, days := range []int{400, 366, 364, 0} {
		e := audit.New(ctx, time.Now().Add(-time.Duration(days)*24*time.Hour), "test.event", "server")
		if err := store.Insert(ctx, e); err != nil {
			t.Fatal(err)
		}
		ids[days] = e.ID
	}

	for _, olderThan := range []time.Duration{364 * 24 * time.Hour, audit.Retention - time.Second, 0, -24 * time.Hour} {
		if _, err := store.Purge(ctx, olderThan); sqlState(err) != "P0001" {
			t.Errorf("purge older than %v: %v", olderThan, err)
		}
	}
	if n := countEvents(t, pool); n != 4 {
		t.Fatalf("a refused purge removed events: %d left", n)
	}

	removed, err := store.Purge(ctx, audit.Retention)
	if err != nil || removed != 2 {
		t.Fatalf("removed %d, %v", removed, err)
	}
	for _, days := range []int{364, 0} {
		readEvent(t, pool, ids[days])
	}
	if n := countEvents(t, pool); n != 2 {
		t.Errorf("%d events left, want 2", n)
	}
	if removed, err := store.Purge(ctx, audit.Retention); err != nil || removed != 0 {
		t.Errorf("second purge removed %d, %v", removed, err)
	}
}

func TestSQLPurgeFunctionIsRestricted(t *testing.T) {
	pool := dbtest.New(t)
	var public, definer bool
	err := pool.QueryRow(t.Context(), `SELECT has_function_privilege('public', oid, 'EXECUTE'), prosecdef
		FROM pg_proc WHERE oid = 'purge_audit_events(interval)'::regprocedure`).Scan(&public, &definer)
	if err != nil {
		t.Fatal(err)
	}
	if public || !definer {
		t.Errorf("executable by everyone: %v, security definer: %v", public, definer)
	}
}
