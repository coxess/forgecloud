package logs_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/logs"
)

func TestSQLStore(t *testing.T) {
	pool := dbtest.New(t)
	ctx := t.Context()
	user, server, project, app := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'A', 'h', 'admin')", user)
	exec("INSERT INTO servers (id, name, public_ipv4, created_by) VALUES ($1, 's', '203.0.113.10', $2)", server, user)
	exec("INSERT INTO projects (id, name, slug, created_by) VALUES ($1, 'P', 'p', $2)", project, user)
	exec("INSERT INTO project_servers (project_id, server_id, granted_by) VALUES ($1, $2, $3)", project, server, user)
	exec(`INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, container_port)
		VALUES ($1, $2, $3, 'web', 'web', 'u', 'main', 80)`, app, project, server)
	number := 0
	deployment := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		number++
		exec(`INSERT INTO deployments (id, application_id, number, type, git_branch, settings, env_enc, config_version, triggered_by)
			VALUES ($1, $2, $3, 'build', 'main', '{}', '\x01', 1, $4)`, id, app, number, user)
		return id
	}

	store := logs.NewSQLStore(pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	line := func(seq int64, content string) logs.Line {
		return logs.Line{Seq: seq, Stream: "stdout", Phase: "building", LoggedAt: at, Content: content}
	}
	appendLines := func(id uuid.UUID, limit int64, lines ...logs.Line) {
		t.Helper()
		if err := store.Append(ctx, id, lines, limit); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id uuid.UUID) (lines []logs.Line, truncated bool, size int64) {
		t.Helper()
		lines, err := store.Lines(ctx, id, 0, logs.MaxPage)
		if err != nil {
			t.Fatal(err)
		}
		if truncated, err = store.Truncated(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "SELECT log_bytes FROM deployments WHERE id = $1", id).Scan(&size); err != nil {
			t.Fatal(err)
		}
		return lines, truncated, size
	}

	id := deployment()
	appendLines(id, 10, line(1, "aaaa"), line(2, "bbbb"))
	// A batch sent again after a lost answer adds nothing, also near the limit.
	appendLines(id, 10, line(1, "aaaa"), line(2, "bbbb"))
	lines, truncated, size := state(id)
	if len(lines) != 2 || truncated || size != 8 || lines[0] != (logs.Line{Seq: 1, Stream: "stdout", Phase: "building", LoggedAt: lines[0].LoggedAt, Content: "aaaa"}) || !lines[0].LoggedAt.Equal(at) {
		t.Fatalf("after a resend: %+v, truncated %v, %d bytes", lines, truncated, size)
	}
	if page, err := store.Lines(ctx, id, 1, 1); err != nil || len(page) != 1 || page[0].Seq != 2 {
		t.Errorf("page %v, %v", page, err)
	}
	// A resend that overlaps new lines stores the new ones that fit.
	appendLines(id, 10, line(2, "bbbb"), line(3, "cc"), line(4, "dd"), line(5, ""))
	if lines, truncated, size = state(id); len(lines) != 3 || !truncated || size != 10 {
		t.Errorf("at the limit: %d lines, truncated %v, %d bytes", len(lines), truncated, size)
	}
	appendLines(id, 100, line(6, "e"))
	if lines, _, _ = state(id); len(lines) != 3 {
		t.Errorf("a truncated log grew")
	}

	appendLines(uuid.New(), 10, line(1, "x"))
	if truncated, err := store.Truncated(ctx, uuid.New()); err != nil || truncated {
		t.Errorf("unknown deployment: %v, %v", truncated, err)
	}

	// Concurrent uploads count every byte once.
	id = deployment()
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			batch := []logs.Line{line(int64(i)+1, strings.Repeat("x", 10)), line(100, "shared")}
			if err := store.Append(ctx, id, batch, 1000); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if lines, truncated, size = state(id); len(lines) != 11 || truncated || size != 106 {
		t.Errorf("concurrent: %d lines, truncated %v, %d bytes", len(lines), truncated, size)
	}
}
