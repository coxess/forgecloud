package telemetry_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/telemetry"
)

func execSQL(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// sqlServer inserts an administrator and a server.
func sqlServer(t *testing.T, pool *pgxpool.Pool) (user, server uuid.UUID) {
	t.Helper()
	user, server = uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	execSQL(t, pool, "INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'A', 'h', 'admin')", user)
	execSQL(t, pool, "INSERT INTO servers (id, name, public_ipv4, created_by) VALUES ($1, 'fra', '203.0.113.1', $2)", server, user)
	return user, server
}

func TestSQLSamples(t *testing.T) {
	pool := dbtest.New(t)
	store := telemetry.NewSQLStore(pool)
	ctx := t.Context()
	_, server := sqlServer(t, pool)
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)

	if _, ok, err := store.Latest(ctx, server); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	if got, err := store.Series(ctx, server, base, base.Add(time.Hour), time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("empty series: %v %v", got, err)
	}

	sample := func(minute int, cpu float64, bytes int64) telemetry.Sample {
		return telemetry.Sample{
			SampledAt: base.Add(time.Duration(minute) * time.Minute), CPUPercent: cpu,
			MemoryUsedBytes: bytes, MemoryTotalBytes: 8 << 30, DiskUsedBytes: 2 * bytes, DiskTotalBytes: 1 << 40,
		}
	}
	for _, s := range []telemetry.Sample{sample(6, 50, 500), sample(0, 10, 100), sample(1, 20, 300)} {
		if err := store.Insert(ctx, server, s); err != nil {
			t.Fatal(err)
		}
	}
	// A second row for the same time is ignored.
	if err := store.Insert(ctx, server, sample(6, 99, 1)); err != nil {
		t.Fatal(err)
	}

	latest, ok, err := store.Latest(ctx, server)
	if err != nil || !ok {
		t.Fatalf("latest: %v %v", ok, err)
	}
	checkSample(t, latest, sample(6, 50, 500))

	got, err := store.Series(ctx, server, base, base.Add(6*time.Minute), 5*time.Minute)
	if err != nil || len(got) != 2 {
		t.Fatalf("series %v %v", got, err)
	}
	checkSample(t, got[0], sample(0, 15, 200))
	checkSample(t, got[1], telemetry.Sample{
		SampledAt: base.Add(5 * time.Minute), CPUPercent: 50,
		MemoryUsedBytes: 500, MemoryTotalBytes: 8 << 30, DiskUsedBytes: 1000, DiskTotalBytes: 1 << 40,
	})
	got, err = store.Series(ctx, server, base.Add(time.Minute), base.Add(5*time.Minute), time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("bounded series %v %v", got, err)
	}
	checkSample(t, got[0], sample(1, 20, 300))

	var pgErr *pgconn.PgError
	if err := store.Insert(ctx, uuid.Must(uuid.NewV7()), sample(0, 1, 1)); !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Errorf("unknown server: %v", err)
	}
}

func checkSample(t *testing.T, got, want telemetry.Sample) {
	t.Helper()
	at := got.SampledAt
	got.SampledAt = want.SampledAt
	if !at.Equal(want.SampledAt) || got != want {
		t.Errorf("sample at %v %+v, want %+v", at, got, want)
	}
}

func TestSQLPurgeSamples(t *testing.T) {
	pool := dbtest.New(t)
	store := telemetry.NewSQLStore(pool)
	ctx := t.Context()
	user, server := sqlServer(t, pool)
	project, app := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	execSQL(t, pool, "INSERT INTO projects (id, name, slug, created_by) VALUES ($1, 'p', 'p', $2)", project, user)
	execSQL(t, pool, "INSERT INTO project_servers (project_id, server_id, granted_by) VALUES ($1, $2, $3)", project, server, user)
	execSQL(t, pool, `INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, container_port)
		VALUES ($1, $2, $3, 'app', 'app', 'https://example.com/r.git', 'main', 80)`, app, project, server)

	cutoff := time.Now().UTC().Truncate(time.Microsecond).Add(-telemetry.Retention)
	for _, at := range []time.Time{cutoff.Add(-time.Second), cutoff} {
		if err := store.Insert(ctx, server, telemetry.Sample{SampledAt: at}); err != nil {
			t.Fatal(err)
		}
		execSQL(t, pool, "INSERT INTO application_metrics (application_id, sampled_at, cpu_percent, memory_used_bytes) VALUES ($1, $2, 1, 1)", app, at)
	}
	if err := store.Purge(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"server_metrics", "application_metrics"} {
		var total, kept int
		err := pool.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE sampled_at = $1) FROM "+table, cutoff).Scan(&total, &kept)
		if err != nil || total != 1 || kept != 1 {
			t.Errorf("%s: %d rows, %d at the cutoff, %v", table, total, kept, err)
		}
	}
}
