package domains_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/domains"
)

func TestSQLStore(t *testing.T) {
	pool := dbtest.New(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	store := domains.NewSQLStore(pool)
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
	user, server, project, app := id(), id(), id(), id()
	exec("INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'A', 'h', 'admin')", user)
	exec("INSERT INTO servers (id, name, public_ipv4, public_ipv6, created_by) VALUES ($1, 's', '203.0.113.10', '2001:db8::1', $2)", server, user)
	exec("INSERT INTO projects (id, name, slug, created_by) VALUES ($1, 'P', 'p', $2)", project, user)
	exec("INSERT INTO project_servers (project_id, server_id, granted_by) VALUES ($1, $2, $3)", project, server, user)
	exec(`INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, container_port)
		VALUES ($1, $2, $3, 'web', 'web', 'u', 'main', 80)`, app, project, server)

	target, err := store.DomainTarget(ctx, app)
	check("target", err, nil)
	if target.ProjectID != project || target.ServerID != server || target.PublicIPv4.String() != "203.0.113.10" || target.PublicIPv6.String() != "2001:db8::1" {
		t.Errorf("target %+v", target)
	}
	_, err = store.DomainTarget(ctx, id())
	check("unknown target", err, domains.ErrNotFound)

	create := func(host string) domains.Domain {
		return domains.Domain{ID: id(), ApplicationID: app, Hostname: host, CreatedAt: now}
	}
	b, a := create("b.example.org"), create("a.example.org")
	check("create", store.CreateDomain(ctx, b, event()), nil)
	check("create", store.CreateDomain(ctx, a, event()), nil)
	check("taken", store.CreateDomain(ctx, create("a.example.org"), event()), domains.ErrNameTaken)
	unknown := create("c.example.org")
	unknown.ApplicationID = id()
	check("unknown application", store.CreateDomain(ctx, unknown, event()), domains.ErrNotFound)

	for name, list := range map[string]func() ([]domains.Domain, error){
		"application": func() ([]domains.Domain, error) { return store.ListDomains(ctx, app) },
		"server":      func() ([]domains.Domain, error) { return store.ServerDomains(ctx, server) },
	} {
		rows, err := list()
		check(name, err, nil)
		if len(rows) != 2 || rows[0].ID != a.ID || rows[1].ID != b.ID || rows[0].Status != domains.PendingDNS || rows[0].ServerID != server {
			t.Errorf("%s domains %+v", name, rows)
		}
	}
	got, err := store.GetDomain(ctx, a.ID)
	check("get", err, nil)
	if got.Hostname != "a.example.org" || got.CheckedAt != nil || got.LastError != nil || !got.CreatedAt.Equal(now) || got.ProjectID != project {
		t.Errorf("domain %+v", got)
	}
	_, err = store.GetDomain(ctx, id())
	check("unknown", err, domains.ErrNotFound)

	generation := func(want int) {
		t.Helper()
		var n int
		check("generation", pool.QueryRow(ctx, "SELECT routes_generation FROM servers WHERE id = $1", server).Scan(&n), nil)
		if n != want {
			t.Errorf("generation %d, want %d", n, want)
		}
	}
	generation(0)
	message := "no record"
	_, err = store.UpdateDomain(ctx, a.ID, func(d *domains.Domain) { d.LastError, d.CheckedAt = &message, &now })
	check("check", err, nil)
	generation(0)
	pending, err := store.PendingDomains(ctx, 10)
	check("pending", err, nil)
	if len(pending) != 2 || pending[0].ID != b.ID || pending[1].LastError == nil || !pending[1].CheckedAt.Equal(now) {
		t.Errorf("never checked must come first: %+v", pending)
	}
	if limited, err := store.PendingDomains(ctx, 1); err != nil || len(limited) != 1 {
		t.Errorf("limit: %v, %v", limited, err)
	}

	// Many checks at once move the domain out of DNS waiting once.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := store.UpdateDomain(ctx, a.ID, func(d *domains.Domain) { d.Status, d.LastError = domains.Provisioning, nil }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	generation(1)
	updated, err := store.UpdateDomain(ctx, a.ID, func(d *domains.Domain) { d.Status = domains.Active })
	check("activate", err, nil)
	if updated.Status != domains.Active || updated.LastError != nil {
		t.Errorf("updated %+v", updated)
	}
	generation(1)
	_, err = store.UpdateDomain(ctx, id(), func(*domains.Domain) {})
	check("update unknown", err, domains.ErrNotFound)

	check("delete pending", store.DeleteDomain(ctx, b.ID, event()), nil)
	generation(1)
	check("delete active", store.DeleteDomain(ctx, a.ID, event()), nil)
	generation(2)
	check("delete again", store.DeleteDomain(ctx, a.ID, event()), domains.ErrNotFound)

	// One host name, many requests.
	errs := make([]error, 8)
	for i := range errs {
		d, e := create("race.example.org"), event()
		wg.Go(func() { errs[i] = store.CreateDomain(ctx, d, e) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, domains.ErrNameTaken) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("%d domains with one host name", won)
	}

	exec("UPDATE applications SET deleted_at = now() WHERE id = $1", app)
	check("removed application", store.CreateDomain(ctx, create("d.example.org"), event()), domains.ErrNotFound)
	if rows, err := store.ServerDomains(ctx, server); err != nil || len(rows) != 0 {
		t.Errorf("domains of a removed application: %v, %v", rows, err)
	}
}
