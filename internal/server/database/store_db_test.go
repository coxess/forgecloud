package database_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/database"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
)

func TestMigrateTwice(t *testing.T) {
	pool := dbtest.Empty(t)
	first, err := database.Migrate(t.Context(), pool)
	if err != nil || first == 0 {
		t.Fatalf("first run: %d, %v", first, err)
	}
	second, err := database.Migrate(t.Context(), pool)
	if err != nil || second != 0 {
		t.Fatalf("second run: %d, %v", second, err)
	}
}

func TestMigrateConcurrently(t *testing.T) {
	pool := dbtest.Empty(t)
	var applied [2]int
	var errs [2]error
	var runs sync.WaitGroup
	for i := range applied {
		runs.Go(func() { applied[i], errs[i] = database.Migrate(t.Context(), pool) })
	}
	runs.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	schema := newSchema(t, pool)
	if int64(applied[0]+applied[1]) != schema.Expected() {
		t.Errorf("applied %v, want %d in total", applied, schema.Expected())
	}
}

func newSchema(t *testing.T, pool *pgxpool.Pool) *database.Schema {
	t.Helper()
	schema, err := database.NewSchema(pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close() })
	return schema
}

func TestSchemaCheck(t *testing.T) {
	pool := dbtest.Empty(t)
	ctx := t.Context()
	schema := newSchema(t, pool)
	if err := schema.Check(ctx); err == nil {
		t.Error("an empty database passed")
	}
	if _, err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := schema.Check(ctx); err != nil {
		t.Fatalf("migrated database: %v", err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, schema.Expected()+1); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES ($1, true)")
	if err := schema.Check(ctx); err == nil {
		t.Error("a newer database passed")
	}
	exec("DELETE FROM goose_db_version WHERE version_id >= $1 - 1")
	if err := schema.Check(ctx); err == nil {
		t.Error("an older database passed")
	}
}

func acquire(t *testing.T, pool *pgxpool.Pool, wait time.Duration) (*database.SchedulerLock, error) {
	t.Helper()
	return database.AcquireSchedulerLock(t.Context(), pool, wait, slog.New(slog.DiscardHandler))
}

func TestSchedulerLockIsExclusive(t *testing.T) {
	pool := dbtest.Empty(t)
	first, err := acquire(t, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Held() {
		t.Error("not held after acquiring")
	}
	if _, err := acquire(t, pool, 0); !errors.Is(err, database.ErrLockHeld) {
		t.Fatalf("second holder: %v", err)
	}

	// A waiting process takes over when the first one stops.
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(500 * time.Millisecond)
		first.Close(context.Background())
	}()
	second, err := acquire(t, pool, 30*time.Second)
	<-released
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(context.Background())
	if first.Held() || !second.Held() {
		t.Errorf("held: first %v, second %v", first.Held(), second.Held())
	}
	first.Close(context.Background()) // closing twice does nothing
}

func TestSchedulerLockIsTakenAgain(t *testing.T) {
	pool := dbtest.Empty(t)
	lock, err := acquire(t, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		lock.Keep(ctx, 50*time.Millisecond)
	}()
	// Close must not run while Keep does.
	defer func() {
		cancel()
		<-done
		lock.Close(context.Background())
	}()

	holder := func() (pid int32) {
		t.Helper()
		err := pool.QueryRow(t.Context(), `SELECT coalesce(max(pid), 0) FROM pg_locks WHERE locktype = 'advisory' AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	old := holder()
	if old == 0 {
		t.Fatal("no advisory lock")
	}
	if _, err := pool.Exec(t.Context(), "SELECT pg_terminate_backend($1)", old); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if pid := holder(); pid != 0 && pid != old && lock.Held() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lock was not taken again")
		}
	}
}
