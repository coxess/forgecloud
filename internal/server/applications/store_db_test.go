package applications_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/projects"
)

// The stores of projects, applications and domains against PostgreSQL.
func TestSQLStores(t *testing.T) {
	pool := dbtest.New(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	event := func() audit.Event { return audit.New(ctx, now, "test", "test") }
	check := func(step string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", step, err, want)
		}
	}
	id := func() uuid.UUID { return uuid.Must(uuid.NewV7()) }
	user, server := id(), id()
	_, err := pool.Exec(ctx, "INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, 'a@example.com', 'A', 'hash', 'admin')", user)
	check("user", err, nil)
	_, err = pool.Exec(ctx, "INSERT INTO servers (id, name, public_ipv4, created_by) VALUES ($1, 'fra-1', '203.0.113.10', $2)", server, user)
	check("server", err, nil)

	teams, apps, names := projects.NewSQLStore(pool), applications.NewSQLStore(pool), domains.NewSQLStore(pool)
	project := projects.Project{ID: id(), Name: "Acme", Slug: "acme", CreatedBy: user, CreatedAt: now}
	check("create project", teams.CreateProject(ctx, project, event()), nil)
	project.ID = id()
	check("same slug", teams.CreateProject(ctx, project, event()), projects.ErrNameTaken)
	list, err := teams.ListProjects(ctx, projects.ListFilter{UserID: user, Limit: 10})
	check("list projects", err, nil)
	projectID := list[0].ID

	a := applications.Application{ID: id(), ProjectID: projectID, ServerID: server, Name: "Web", Slug: "web",
		GitURL: "https://github.com/a/b", GitBranch: "main", ContextDir: ".", DockerfilePath: "Dockerfile",
		ContainerPort: 80, HealthTimeoutSeconds: 60, MemoryMB: 512, CPUMillis: 1000, CreatedAt: now}
	check("no grant", apps.CreateApplication(ctx, a, "github.com", event()), applications.ErrNotGranted)
	check("grant", teams.GrantServer(ctx, projectID, server, user, event()), nil)
	credential := projects.Credential{ID: id(), ProjectID: projectID, Name: "ci", Host: "gitlab.com", Username: "x", TokenEnc: []byte{1}, CreatedBy: user, CreatedAt: now}
	check("credential", teams.CreateCredential(ctx, credential, event()), nil)
	a.GitCredentialID = credential.ID
	check("other host", apps.CreateApplication(ctx, a, "github.com", event()), applications.ErrCredential)
	check("create", apps.CreateApplication(ctx, a, "gitlab.com", event()), nil)
	check("used credential", teams.DeleteCredential(ctx, projectID, credential.ID, event()), projects.ErrInUse)
	check("used grant", teams.WithdrawServer(ctx, projectID, server, now, event()), projects.ErrInUse)

	check("set", apps.ChangeEnvVars(ctx, a.ID, user, now, func([]applications.EnvVar) ([]applications.EnvVar, []string, audit.Event, error) {
		return []applications.EnvVar{{Key: "A", ValueEnc: []byte{2}, IsSecret: true}}, nil, event(), nil
	}), nil)
	got, err := apps.GetApplication(ctx, a.ID)
	check("get", err, nil)
	if got.ConfigVersion != 2 || got.ServerStatus != "pending" {
		t.Errorf("application = %+v", got)
	}

	d := domains.Domain{ID: id(), ApplicationID: a.ID, Hostname: "app.example.org", CreatedAt: now}
	check("domain", names.CreateDomain(ctx, d, event()), nil)
	d.ID = id()
	check("same domain", names.CreateDomain(ctx, d, event()), domains.ErrNameTaken)
	pending, err := names.PendingDomains(ctx, 10)
	check("pending", err, nil)
	_, err = names.UpdateDomain(ctx, pending[0].ID, func(d *domains.Domain) { d.Status = domains.Provisioning })
	check("update domain", err, nil)

	_, hadDomains, err := apps.DeleteApplication(ctx, a.ID, now, event())
	check("delete", err, nil)
	var generation int
	check("generation", pool.QueryRow(ctx, "SELECT routes_generation FROM servers WHERE id = $1", server).Scan(&generation), nil)
	if !hadDomains || generation != 2 {
		t.Errorf("domains %v, generation %d", hadDomains, generation)
	}
	check("unused grant", teams.WithdrawServer(ctx, projectID, server, now, event()), nil)
	check("unused credential", teams.DeleteCredential(ctx, projectID, credential.ID, event()), nil)
}
