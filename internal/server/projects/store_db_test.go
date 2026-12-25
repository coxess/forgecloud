package projects_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/projects"
)

func TestSQLStore(t *testing.T) {
	pool := dbtest.New(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	store := projects.NewSQLStore(pool)
	id := func() uuid.UUID { return uuid.Must(uuid.NewV7()) }
	event := func() audit.Event { return audit.New(ctx, now, "test", "test") }
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", step, err, want)
		}
	}
	user, other, server := id(), id(), id()
	exec("INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'A', 'h', 'admin')", user)
	exec("INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'b@example.com', 'B', 'h', 'member')", other)
	exec("INSERT INTO servers (id, name, public_ipv4, created_by) VALUES ($1, 'fra-1', '203.0.113.10', $2)", server, user)

	first := projects.Project{ID: id(), Name: "Acme", Slug: "acme", CreatedBy: user, CreatedAt: now}
	check("create", store.CreateProject(ctx, first, event()), nil)
	second := projects.Project{ID: id(), Name: "Beta", Slug: "beta", CreatedBy: other, CreatedAt: now}
	check("create", store.CreateProject(ctx, second, event()), nil)

	got, err := store.GetProject(ctx, first.ID, user)
	check("get", err, nil)
	if got.Name != "Acme" || got.Slug != "acme" || got.Role != authz.ProjectRole("owner") || !got.CreatedAt.Equal(now) {
		t.Errorf("project %+v", got)
	}
	got, err = store.GetProject(ctx, first.ID, other)
	check("get as stranger", err, nil)
	if got.Role != "" {
		t.Errorf("stranger role %q", got.Role)
	}
	_, err = store.GetProject(ctx, id(), user)
	check("unknown", err, projects.ErrNotFound)

	list := func(f projects.ListFilter, want ...uuid.UUID) {
		t.Helper()
		rows, err := store.ListProjects(ctx, f)
		check("list", err, nil)
		if len(rows) != len(want) {
			t.Fatalf("list %+v: %v", f, rows)
		}
		for i, r := range rows {
			if r.ID != want[i] {
				t.Errorf("list %+v: %v", f, rows)
			}
		}
	}
	list(projects.ListFilter{UserID: user, Limit: 10}, first.ID)
	list(projects.ListFilter{UserID: user, All: true, Limit: 10}, second.ID, first.ID)
	list(projects.ListFilter{UserID: user, All: true, Limit: 1}, second.ID)
	list(projects.ListFilter{UserID: user, All: true, Limit: 10, Before: second.ID}, first.ID)

	check("unknown server", store.GrantServer(ctx, first.ID, id(), user, event()), projects.ErrNotFound)
	check("withdraw ungranted", store.WithdrawServer(ctx, first.ID, server, now, event()), projects.ErrNotFound)
	// Granting is idempotent, also when done at once, and revives a withdrawal.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := store.GrantServer(ctx, first.ID, server, user, event()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	servers := func(want int) {
		t.Helper()
		rows, err := store.ListProjectServers(ctx, first.ID)
		check("servers", err, nil)
		if len(rows) != want {
			t.Fatalf("servers %+v", rows)
		}
		if want == 1 && (rows[0].ID != server || rows[0].Name != "fra-1" || rows[0].Status != "pending" ||
			rows[0].PublicIPv4.String() != "203.0.113.10" || rows[0].PublicIPv6.IsValid()) {
			t.Errorf("server %+v", rows[0])
		}
	}
	servers(1)
	check("withdraw", store.WithdrawServer(ctx, first.ID, server, now, event()), nil)
	servers(0)
	check("grant again", store.GrantServer(ctx, first.ID, server, user, event()), nil)
	servers(1)

	credential := projects.Credential{ID: id(), ProjectID: first.ID, Name: "ci", Host: "github.com", Username: "x", TokenEnc: []byte{1}, CreatedBy: user, CreatedAt: now}
	check("credential", store.CreateCredential(ctx, credential, event()), nil)
	duplicate := credential
	duplicate.ID = id()
	check("same name", store.CreateCredential(ctx, duplicate, event()), projects.ErrNameTaken)
	credentials, err := store.ListCredentials(ctx, first.ID)
	check("credentials", err, nil)
	if len(credentials) != 1 || credentials[0].Name != "ci" || credentials[0].Host != "github.com" || credentials[0].TokenEnc != nil {
		t.Errorf("credentials %+v", credentials)
	}
	check("foreign credential", store.DeleteCredential(ctx, second.ID, credential.ID, event()), projects.ErrNotFound)

	// A live application keeps its server and credential, a removed one does not.
	app := id()
	exec(`INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, git_credential_id, container_port)
		VALUES ($1, $2, $3, 'web', 'web', 'u', 'main', $4, 80)`, app, first.ID, server, credential.ID)
	check("used server", store.WithdrawServer(ctx, first.ID, server, now, event()), projects.ErrInUse)
	check("used credential", store.DeleteCredential(ctx, first.ID, credential.ID, event()), projects.ErrInUse)
	exec("UPDATE applications SET deleted_at = now(), git_credential_id = NULL WHERE id = $1", app)
	check("withdraw", store.WithdrawServer(ctx, first.ID, server, now, event()), nil)
	check("delete credential", store.DeleteCredential(ctx, first.ID, credential.ID, event()), nil)
	check("delete again", store.DeleteCredential(ctx, first.ID, credential.ID, event()), projects.ErrNotFound)

	// One slug, many requests.
	errs := make([]error, 8)
	for i := range errs {
		p := projects.Project{ID: id(), Name: "Same", Slug: "same", CreatedBy: user, CreatedAt: now}
		e := event()
		wg.Go(func() { errs[i] = store.CreateProject(ctx, p, e) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, projects.ErrNameTaken) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("%d projects with one slug", won)
	}
}
