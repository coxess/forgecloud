package httpapi

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/authz"
)

// fakeDNS answers from a map and reports other names as not found.
type fakeDNS map[string][]netip.Addr

func (d fakeDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := d[host]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

type fixture struct {
	project, application, credential, domain uuid.UUID
}

func (e *env) post(token, path string, body any, want int) response {
	e.t.Helper()
	res := e.do(request{method: "POST", path: basePath + path, cookie: token, body: body})
	if res.Code != want {
		e.t.Fatalf("POST %s: %d %s, want %d", path, res.Code, res.Body, want)
	}
	return res
}

func application(server uuid.UUID, slug string) map[string]any {
	return map[string]any{"name": "Web", "slug": slug, "server_id": server,
		"git_url": "https://github.com/acme/web.git", "git_branch": "main", "container_port": 3000}
}

// fixture creates a project with one of everything that the operation needs.
func (e *env) fixture(admin string, server uuid.UUID, operation string) fixture {
	e.t.Helper()
	var f fixture
	f.project = decode[apiv1.Project](e.t, e.post(admin, "/projects", map[string]any{"name": "Acme", "slug": "acme"}, 201)).Id
	path := "/projects/" + f.project.String()
	grant := e.do(request{method: "PUT", path: basePath + path + "/servers/" + server.String(), cookie: admin})
	if grant.Code != 204 {
		e.t.Fatalf("grant: %d %s", grant.Code, grant.Body)
	}
	f.credential = decode[apiv1.GitCredential](e.t, e.post(admin, path+"/git-credentials",
		map[string]any{"name": "ci", "host": "github.com", "username": "x", "token": "token-canary"}, 201)).Id
	// A grant can only be withdrawn while the project has nothing there.
	if operation == "WithdrawProjectServer" {
		return f
	}
	f.application = decode[apiv1.Application](e.t, e.post(admin, path+"/applications", application(server, "web"), 201)).Id
	f.domain = decode[apiv1.Domain](e.t, e.post(admin, "/applications/"+f.application.String()+"/domains",
		map[string]any{"hostname": "app.example.org"}, 201)).Id
	return f
}

func (f fixture) fill(path string, server uuid.UUID) string {
	return strings.NewReplacer("{serverId}", server.String(), "{projectId}", f.project.String(),
		"{applicationId}", f.application.String(), "{credentialId}", f.credential.String(),
		"{domainId}", f.domain.String(), "{volumeId}", volumeID.String()).Replace(path)
}

func (f fixture) body(operation string, server uuid.UUID) (any, bool) {
	body, ok := map[string]any{
		"CreateProject":       map[string]any{"name": "Other", "slug": "other"},
		"CreateGitCredential": map[string]any{"name": "other", "host": "github.com", "username": "x", "token": "t"},
		"CreateApplication":   application(server, "api"),
		"UpdateApplication":   map[string]any{"name": "Site"},
		"UpdateEnvVars":       map[string]any{"set": []any{map[string]any{"key": "A", "value": "1"}}},
		"CreateDomain":        map[string]any{"hostname": "www.example.org"},
		"CreateVolume":        map[string]any{"name": "files", "mount_path": "/files"},
	}[operation]
	return body, ok
}

func TestApplicationSettingsAndSecrets(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signIn("admin@example.com", authz.Admin)
	server := e.createServer(admin, "fra-1").Server.Id
	f := e.fixture(admin, server, "")
	app := basePath + "/applications/" + f.application.String()
	projectPath := basePath + "/projects/" + f.project.String()

	details := decode[apiv1.Project](t, e.do(request{method: "GET", path: projectPath, cookie: admin}))
	if c := details.GitCredentials; c == nil || len(*c) != 1 || (*c)[0].Host != "github.com" {
		t.Errorf("credential summary = %v", c)
	}
	viewer, viewerID := e.signIn("viewer@example.com", authz.Member)
	e.apps.SetRole(f.project, viewerID, authz.Viewer)
	if d := decode[apiv1.Project](t, e.do(request{method: "GET", path: projectPath, cookie: viewer})); d.GitCredentials != nil {
		t.Errorf("a viewer sees %v", *d.GitCredentials)
	}

	got := e.do(request{method: "GET", path: app, cookie: admin})
	a := decode[apiv1.Application](t, got)
	if a.Status != "not_deployed" || a.RolloutStrategy != "start_first" || a.MemoryMb != 512 || a.ContextDir != "." || a.PendingChanges {
		t.Errorf("application = %+v", a)
	}

	for field, value := range map[string]any{
		"git_url": "https://token@github.com/a/b", "git_branch": "-x", "context_dir": "../up",
		"dockerfile_path": "/etc/passwd", "health_path": "a b",
	} {
		res := e.do(request{method: "PATCH", path: app, cookie: admin, body: map[string]any{field: value}})
		if res.Code != 422 || !strings.HasPrefix(res.fields(t)[0], field+":") {
			t.Errorf("%s: %d %s", field, res.Code, res.Body)
		}
	}
	for _, url := range []string{"http://github.com/a", "https://127.0.0.1/a", "https://github.com:8443/a",
		"https://github.com/a?x=1", "https://github.com", "https://localhost/a"} {
		if res := e.do(request{method: "PATCH", path: app, cookie: admin, body: map[string]any{"git_url": url}}); res.Code != 422 {
			t.Errorf("%s: %d %s", url, res.Code, res.Body)
		}
	}

	// A token is only ever bound to its own host.
	bind := e.do(request{method: "PATCH", path: app, cookie: admin, body: map[string]any{"git_credential_id": f.credential}})
	if bind.Code != 200 {
		t.Fatalf("bind: %d %s", bind.Code, bind.Body)
	}
	moved := e.do(request{method: "PATCH", path: app, cookie: admin, body: map[string]any{"git_url": "https://evil.example.net/a"}})
	if moved.Code != 422 || moved.fields(t)[0] != "git_credential_id:credential_mismatch" {
		t.Errorf("moved: %d %s", moved.Code, moved.Body)
	}
	auth, err := e.api.applications.GitAuth(t.Context(), f.application)
	if err != nil || auth.Token.Expose() != "token-canary" {
		t.Errorf("git auth = %v, %v", auth, err)
	}
	used := e.do(request{method: "DELETE", path: projectPath + "/git-credentials/" + f.credential.String(), cookie: admin})
	if used.Code != 409 || used.problem(t).Code != "resource_in_use" {
		t.Errorf("delete used credential: %d %s", used.Code, used.Body)
	}
	cleared := e.do(request{method: "PATCH", path: app, cookie: admin, body: map[string]any{"git_credential_id": nil}})
	if cleared.Code != 200 || decode[apiv1.Application](t, cleared).GitCredentialId != nil {
		t.Errorf("clear: %d %s", cleared.Code, cleared.Body)
	}
	withdraw := e.do(request{method: "DELETE", path: projectPath + "/servers/" + server.String(), cookie: admin})
	if withdraw.Code != 409 {
		t.Errorf("withdraw with applications: %d %s", withdraw.Code, withdraw.Body)
	}

	env := e.do(request{method: "PATCH", path: app + "/env", cookie: admin, body: map[string]any{"set": []any{
		map[string]any{"key": "SECRET", "value": "secret-canary"},
		map[string]any{"key": "LEVEL", "value": "info", "is_secret": false},
	}}})
	if env.Code != 200 || strings.Contains(env.Body.String(), "secret-canary") || !strings.Contains(env.Body.String(), `"info"`) {
		t.Errorf("env: %d %s", env.Code, env.Body)
	}
	values, err := e.api.applications.Env(t.Context(), f.application)
	if err != nil || len(values) != 2 || values[1].Value.Expose() != "secret-canary" || !values[1].IsSecret {
		t.Errorf("decrypted = %v, %v", values, err)
	}
	port := e.do(request{method: "PATCH", path: app + "/env", cookie: admin, body: map[string]any{"set": []any{map[string]any{"key": "PORT", "value": "1"}}}})
	if port.Code != 422 || port.fields(t)[0] != "set.0.key:reserved" {
		t.Errorf("PORT: %d %s", port.Code, port.Body)
	}
	big := []any{}
	for _, key := range strings.Split("A B C D E F G H I", " ") {
		big = append(big, map[string]any{"key": key, "value": strings.Repeat("v", 32<<10)})
	}
	if res := e.do(request{method: "PATCH", path: app + "/env", cookie: admin, body: map[string]any{"set": big}}); res.Code != 422 {
		t.Errorf("too much: %d", res.Code)
	}
	for _, event := range e.audit.Events() {
		for _, v := range event.Details {
			if s, ok := v.(string); ok && strings.Contains(s, "canary") {
				t.Errorf("audit holds a secret: %+v", event)
			}
		}
	}

	e.apps.SetDeploying(f.application, true)
	busy := e.do(request{method: "DELETE", path: app, cookie: admin})
	if busy.Code != 409 || busy.problem(t).Code != "operation_in_progress" {
		t.Errorf("delete while deploying: %d %s", busy.Code, busy.Body)
	}
}

func TestDomainCheck(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signIn("admin@example.com", authz.Admin)
	server := e.createServer(admin, "fra-1").Server.Id
	f := e.fixture(admin, server, "")
	domainPath := "/domains/" + f.domain.String() + "/check"
	check := func() apiv1.Domain {
		return decode[apiv1.Domain](t, e.post(admin, domainPath, nil, 200))
	}

	if d := check(); d.Status != "pending_dns" || d.LastError == nil || len(d.ExpectedRecords) != 1 {
		t.Errorf("no records: %+v", d)
	}
	right, wrong := netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("2001:db8::bad")
	e.dns["app.example.org"] = []netip.Addr{right, wrong}
	if d := check(); d.Status != "pending_dns" || !strings.Contains(*d.LastError, wrong.String()) {
		t.Errorf("stray record: %+v", d)
	}
	if routes, err := e.api.domains.Routes(t.Context(), server); err != nil || len(routes) != 0 {
		t.Errorf("routes = %v, %v", routes, err)
	}
	e.dns["app.example.org"] = []netip.Addr{right}
	if d := check(); d.Status != "provisioning" || d.LastError != nil {
		t.Errorf("right records: %+v", d)
	}
	if routes, err := e.api.domains.Routes(t.Context(), server); err != nil || len(routes) != 1 {
		t.Errorf("routes = %v, %v", routes, err)
	}
	report := func(ok bool, want apiv1.DomainStatus) {
		t.Helper()
		if err := e.api.domains.ReportCertificate(t.Context(), server, "app.example.org", ok, "expired"); err != nil {
			t.Fatal(err)
		}
		if d := check(); d.Status != want {
			t.Errorf("after report %v: %s, want %s", ok, d.Status, want)
		}
	}
	report(false, "provisioning")
	report(true, "active")
	if err := e.api.domains.ReportCertificate(t.Context(), server, "app.example.org", false, "expired"); err != nil {
		t.Fatal(err)
	}
	// Checking an error again starts provisioning again.
	if d := check(); d.Status != "provisioning" {
		t.Errorf("check again: %+v", d)
	}

	for name, code := range map[string]string{
		"*.example.org": "invalid_hostname", "localhost": "invalid_hostname", "192.0.2.1": "invalid_hostname",
		"Forge.Example.com.": "reserved",
	} {
		res := e.post(admin, "/applications/"+f.application.String()+"/domains", map[string]any{"hostname": name}, 422)
		if res.fields(t)[0] != "hostname:"+code {
			t.Errorf("%s: %s", name, res.Body)
		}
	}
	e.post(admin, "/applications/"+f.application.String()+"/domains", map[string]any{"hostname": "APP.example.org"}, 409)
}
