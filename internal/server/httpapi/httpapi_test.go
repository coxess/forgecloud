package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/jobs/jobstest"
	"github.com/coxess/forgecloud/internal/server/projects"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const password = "a long test passphrase"

type env struct {
	t       *testing.T
	clock   *servertest.Clock
	audit   *servertest.AuditLog
	users   *servertest.Identity
	store   *servertest.Servers
	rows    *servertest.Metrics
	hasher  *identity.Hasher
	auth    *identity.Service
	servers *servers.Service
	api     *api
	spec    routers.Router
	apps    *servertest.Apps
	dns     fakeDNS
	queue   *jobstest.Store
	// observed collects "method route status" of every request.
	observed []string
}

func newEnv(t *testing.T, change ...func(*Options)) *env {
	t.Helper()
	log := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	e := &env{t: t, clock: servertest.NewClock(), audit: &servertest.AuditLog{}, rows: servertest.NewMetrics()}
	e.users, e.store = servertest.NewIdentity(e.audit), servertest.NewServers(e.audit)
	recorder := audit.NewRecorder(e.audit, slog.New(slog.DiscardHandler))
	e.hasher = identity.NewHasher(identity.Params{Memory: 64, Time: 1, Threads: 1}, 2)
	var err error
	e.auth, err = identity.NewService(t.Context(), e.users, e.hasher, recorder, e.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ring, err := secrets.ParseKeyring(secret.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ca.Create(t.TempDir(), secrets.NewBox(ring), e.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	public := &url.URL{Scheme: "https", Host: "forge.example.com"}
	e.servers = servers.NewService(e.store, authority, telemetry.NewService(e.rows, e.clock.Now), recorder,
		&servertest.Connections{}, log, e.clock.Now, servers.Config{PublicURL: public, AgentPort: "7443", Version: "0.1.0"})
	e.apps, e.dns = servertest.NewApps(e.audit, e.store), fakeDNS{}
	box := secrets.NewBox(ring)
	teams := projects.NewService(e.apps, box, recorder, e.clock.Now)
	o := Options{
		Projects:     teams,
		Applications: applications.NewService(e.apps, teams, box, recorder, log, e.clock.Now, applications.Config{}),
		Domains: domains.NewService(e.apps, teams, e.dns, recorder, e.clock.Now,
			domains.Config{Reserved: public.Hostname()}),
		Identity: e.auth, Servers: e.servers, PublicURL: public, Log: log, Now: e.clock.Now,
		Observe: func(method, route string, status int, _ time.Duration) {
			e.observed = append(e.observed, method+" "+route+" "+strconv.Itoa(status))
		},
	}
	e.withDeployments(&o, box)
	for _, f := range change {
		f(&o)
	}
	if e.api, err = newAPI(o); err != nil {
		t.Fatal(err)
	}
	spec, err := apiv1.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	if e.spec, err = gorillamux.NewRouter(spec); err != nil {
		t.Fatal(err)
	}
	return e
}

type request struct {
	method, path string
	// body is sent as it is when a string, otherwise encoded as JSON.
	body    any
	cookie  string
	headers map[string]string
	remote  string
}

type response struct {
	*httptest.ResponseRecorder
}

// problem decodes an error response.
func (r response) problem(t *testing.T) apiv1.Problem {
	t.Helper()
	var p apiv1.Problem
	if err := json.Unmarshal(r.Body.Bytes(), &p); err != nil || p.Code == "" {
		t.Fatalf("status %d, not a problem: %q", r.Code, r.Body.String())
	}
	return p
}

func (r response) fields(t *testing.T) []string {
	t.Helper()
	p := r.problem(t)
	var fields []string
	if p.Errors != nil {
		for _, f := range *p.Errors {
			fields = append(fields, f.Field+":"+f.Code)
		}
	}
	return fields
}

func decode[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
		t.Fatalf("status %d: %v in %q", r.Code, err, r.Body.String())
	}
	return v
}

func (e *env) do(in request) response {
	e.t.Helper()
	var body io.Reader
	switch b := in.body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		body = bytes.NewReader(data)
	}
	r := httptest.NewRequestWithContext(e.t.Context(), in.method, "https://forge.example.com"+in.path, body)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if in.cookie != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: in.cookie})
	}
	for k, v := range in.headers {
		r.Header.Set(k, v)
	}
	if in.remote != "" {
		r.RemoteAddr = in.remote
	}
	w := httptest.NewRecorder()
	e.api.handler.ServeHTTP(w, r)
	res := response{w}
	if w.Header().Get("X-Request-ID") == "" {
		e.t.Errorf("%s %s: no X-Request-ID", in.method, in.path)
	}
	if w.Code >= 400 && w.Body.Len() > 0 && strings.HasPrefix(in.path, "/") {
		if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
			e.t.Errorf("%s %s: %d with content type %q", in.method, in.path, w.Code, ct)
		} else if p := res.problem(e.t); p.Status != w.Code || p.RequestId == nil || *p.RequestId != w.Header().Get("X-Request-ID") {
			e.t.Errorf("%s %s: problem %+v does not match the response", in.method, in.path, p)
		}
	}
	e.validateResponse(r, res)
	return res
}

// validateResponse checks documented operations against the OpenAPI document.
func (e *env) validateResponse(r *http.Request, res response) {
	e.t.Helper()
	route, params, err := e.spec.FindRoute(r)
	if err != nil {
		return
	}
	err = openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
		Status:                 res.Code,
		Header:                 res.Header(),
		Body:                   io.NopCloser(bytes.NewReader(res.Body.Bytes())),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	})
	if err != nil {
		e.t.Errorf("%s %s: response does not match the document: %v", r.Method, r.URL.Path, err)
	}
}

// signIn creates an account and returns its session token and ID.
func (e *env) signIn(email string, role authz.InstanceRole) (string, uuid.UUID) {
	e.t.Helper()
	hash, err := e.hasher.Hash(e.t.Context(), secret.New(password))
	if err != nil {
		e.t.Fatal(err)
	}
	account := servertest.Credentials(email, "Test", role, hash)
	e.users.AddUser(account)
	signed, err := e.auth.Login(e.t.Context(), identity.LoginInput{Email: email, Password: secret.New(password)})
	if err != nil {
		e.t.Fatal(err)
	}
	return signed.Token.Expose(), account.ID
}

func (e *env) createServer(token, name string) apiv1.CreateServerResponse {
	e.t.Helper()
	res := e.do(request{method: "POST", path: "/api/v1/servers", cookie: token,
		body: map[string]any{"name": name, "public_ipv4": "203.0.113.10"}})
	if res.Code != http.StatusCreated {
		e.t.Fatalf("create server: %d %s", res.Code, res.Body)
	}
	return decode[apiv1.CreateServerResponse](e.t, res)
}

func sessionValue(t *testing.T, res response) string {
	t.Helper()
	for _, c := range res.Result().Cookies() {
		if c.Name == sessionCookie {
			return c.Value
		}
	}
	t.Fatalf("no session cookie in %v", res.Header())
	return ""
}

func TestBootstrapLoginLogout(t *testing.T) {
	e := newEnv(t)
	token, _, err := e.auth.CreateBootstrapToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"token": token.Expose(), "email": "admin@example.com", "display_name": "Admin", "password": password}
	res := e.do(request{method: "POST", path: "/api/v1/auth/bootstrap", body: body, headers: map[string]string{"User-Agent": "test"}})
	if res.Code != http.StatusCreated {
		t.Fatalf("bootstrap: %d %s", res.Code, res.Body)
	}
	first := sessionValue(t, res)
	header := res.Header().Get("Set-Cookie")
	for _, attribute := range []string{"Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(header, attribute) {
			t.Errorf("cookie %q lacks %s", header, attribute)
		}
	}
	if strings.Contains(header, "Domain=") {
		t.Errorf("a __Host- cookie has no Domain: %q", header)
	}
	if user := decode[apiv1.SessionResponse](t, res).User; user.InstanceRole != apiv1.Admin || user.Email != "admin@example.com" {
		t.Errorf("user = %+v", user)
	}
	if me := e.do(request{method: "GET", path: "/api/v1/auth/me", cookie: first}); me.Code != 200 {
		t.Fatalf("me: %d", me.Code)
	}
	again := e.do(request{method: "POST", path: "/api/v1/auth/bootstrap", body: body})
	if again.Code != 409 || again.problem(t).Code != "already_exists" {
		t.Errorf("second bootstrap: %d %s", again.Code, again.Body)
	}

	wrong := e.do(request{method: "POST", path: "/api/v1/auth/login", body: map[string]any{"email": "admin@example.com", "password": "wrong wrong wrong"}})
	unknown := e.do(request{method: "POST", path: "/api/v1/auth/login", body: map[string]any{"email": "nobody@example.com", "password": password}})
	if wrong.Code != 401 || wrong.problem(t).Code != "invalid_credentials" || *unknown.problem(t).Detail != *wrong.problem(t).Detail {
		t.Errorf("wrong password %d %s, unknown user %s", wrong.Code, wrong.Body, unknown.Body)
	}

	// Signing in again with the old cookie replaces that session.
	res = e.do(request{method: "POST", path: "/api/v1/auth/login", cookie: first, body: map[string]any{"email": "admin@example.com", "password": password}})
	if res.Code != 200 {
		t.Fatalf("login: %d %s", res.Code, res.Body)
	}
	second := sessionValue(t, res)
	if second == first || e.users.SessionCount() != 1 {
		t.Errorf("sessions = %d", e.users.SessionCount())
	}
	out := e.do(request{method: "POST", path: "/api/v1/auth/logout", cookie: second})
	if out.Code != 204 || !strings.Contains(out.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Errorf("logout: %d %q", out.Code, out.Header().Get("Set-Cookie"))
	}
	if me := e.do(request{method: "GET", path: "/api/v1/auth/me", cookie: second}); me.Code != 401 || me.problem(t).Code != "unauthenticated" {
		t.Errorf("after logout: %d %s", me.Code, me.Body)
	}
}

// Every operation is called without a session, as a member with and without a
// grant for the server, and as an administrator. A new operation fails the test
// until its permissions are listed.
func TestEveryOperationByRole(t *testing.T) {
	type expectation struct{ anonymous, member, granted, admin int }
	table := map[string]expectation{
		"Bootstrap":             {409, 409, 409, 409},
		"Login":                 {200, 200, 200, 200},
		"Logout":                {401, 204, 204, 204},
		"GetMe":                 {401, 200, 200, 200},
		"GetOverview":           {401, 200, 200, 200},
		"ListServers":           {401, 200, 200, 200},
		"CreateServer":          {401, 403, 403, 201},
		"GetServer":             {401, 404, 200, 200},
		"UpdateServer":          {401, 404, 403, 200},
		"DeleteServer":          {401, 404, 403, 204},
		"CreateEnrollmentToken": {401, 404, 403, 201},
		"RevokeServer":          {401, 404, 403, 200},
		"GetServerMetrics":      {401, 404, 200, 200},
		// The member is a stranger to the project, or with the grant its
		// developer.
		"ListProjects":          {401, 200, 200, 200},
		"CreateProject":         {401, 201, 201, 201},
		"GetProject":            {401, 404, 200, 200},
		"ListProjectServers":    {401, 404, 200, 200},
		"GrantProjectServer":    {401, 404, 403, 204},
		"WithdrawProjectServer": {401, 404, 403, 204},
		"ListGitCredentials":    {401, 404, 403, 200},
		"CreateGitCredential":   {401, 404, 403, 201},
		"DeleteGitCredential":   {401, 404, 403, 204},
		"ListApplications":      {401, 404, 200, 200},
		"CreateApplication":     {401, 404, 201, 201},
		"GetApplication":        {401, 404, 200, 200},
		"UpdateApplication":     {401, 404, 200, 200},
		"DeleteApplication":     {401, 404, 403, 202},
		"ListEnvVars":           {401, 404, 200, 200},
		"UpdateEnvVars":         {401, 404, 200, 200},
		"ListDomains":           {401, 404, 200, 200},
		"CreateDomain":          {401, 404, 201, 201},
		"CheckDomain":           {401, 404, 200, 200},
		"DeleteDomain":          {401, 404, 204, 204},
		"ListDeployments":       {401, 404, 200, 200},
		"CreateDeployment":      {401, 404, 202, 202},
		"GetDeployment":         {401, 404, 200, 200},
		"CancelDeployment":      {401, 404, 200, 200},
		"GetDeploymentLogs":     {401, 404, 200, 200},
		"StartApplication":      {401, 404, 202, 202},
		"StopApplication":       {401, 404, 202, 202},
		"RestartApplication":    {401, 404, 202, 202},
		"ListVolumes":           {401, 404, 200, 200},
		"CreateVolume":          {401, 404, 201, 201},
		"DeleteVolume":          {401, 404, 403, 202},
	}
	spec, err := apiv1.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			want, known := table[op.OperationID]
			if !known {
				t.Errorf("%s has no expected permissions", op.OperationID)
				continue
			}
			seen++
			for role, status := range []int{want.anonymous, want.member, want.granted, want.admin} {
				// A fresh state, since some operations remove the server.
				e := newEnv(t)
				admin, _ := e.signIn("admin@example.com", authz.Admin)
				server := e.createServer(admin, "fra-1").Server.Id
				f := e.fixture(admin, server, op.OperationID)
				deployment := e.deployable(admin, f, server, op.OperationID)
				cookie := ""
				switch role {
				case 1, 2:
					var member uuid.UUID
					cookie, member = e.signIn("dev@example.com", authz.Member)
					if role == 2 {
						e.store.Grant(server, member)
						e.apps.SetRole(f.project, member, authz.Developer)
						e.queue.Roles[[2]uuid.UUID{f.project, member}] = "developer"
					}
				case 3:
					cookie = admin
				}
				in := request{method: method, path: basePath + strings.Replace(f.fill(path, server), "{deploymentId}", deployment.String(), 1), cookie: cookie}
				switch op.OperationID {
				case "Bootstrap":
					in.body = map[string]any{"token": "x", "email": "a@example.com", "display_name": "A", "password": password}
				case "Login":
					in.body = map[string]any{"email": "admin@example.com", "password": password}
				case "CreateServer":
					in.body = map[string]any{"name": "ams-1", "public_ipv6": "2001:db8::1"}
				case "UpdateServer":
					in.body = map[string]any{"name": "fra-2"}
				default:
					if op.OperationID == "CreateDeployment" {
						in.body = map[string]any{"type": "build"}
					}
					if body, ok := f.body(op.OperationID, server); ok {
						in.body = body
					}
				}
				if res := e.do(in); res.Code != status {
					t.Errorf("%s as role %d: %d %s, want %d", op.OperationID, role, res.Code, res.Body, status)
				}
			}
		}
	}
	if seen != len(table) {
		t.Errorf("%d operations in the document, %d expected", seen, len(table))
	}
}

func TestValidation(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signIn("admin@example.com", authz.Admin)
	server := e.createServer(admin, "fra-1").Server.Id.String()

	for _, c := range []struct {
		name   string
		in     request
		status int
		code   string
		fields []string
	}{
		{name: "not JSON", in: request{method: "POST", path: "/api/v1/servers", body: "{\"name\":"}, status: 400, code: "malformed_request"},
		{name: "no body", in: request{method: "POST", path: "/api/v1/servers"}, status: 400, code: "malformed_request"},
		{name: "not JSON content", in: request{method: "POST", path: "/api/v1/servers", body: "name=x", headers: map[string]string{"Content-Type": "text/plain"}}, status: 400, code: "malformed_request"},
		{name: "too large", in: request{method: "POST", path: "/api/v1/servers", body: `{"name":"` + strings.Repeat("a", maxBody) + `"}`}, status: 400, code: "malformed_request"},
		{name: "unknown field", in: request{method: "POST", path: "/api/v1/servers", body: map[string]any{"name": "x", "public_ipv4": "203.0.113.1", "extra": 1}}, status: 422, code: "validation_failed", fields: []string{"extra:unknown_field"}},
		{name: "wrong case", in: request{method: "PATCH", path: "/api/v1/servers/" + server, body: map[string]any{"Name": "x"}}, status: 422, code: "validation_failed", fields: []string{"Name:unknown_field"}},
		{name: "missing and too long", in: request{method: "POST", path: "/api/v1/servers", body: map[string]any{"public_ipv4": 5}}, status: 422, code: "validation_failed", fields: []string{"name:required", "public_ipv4:invalid_type"}},
		{name: "null name", in: request{method: "PATCH", path: "/api/v1/servers/" + server, body: `{"name":null}`}, status: 422, code: "validation_failed", fields: []string{"name:invalid_type"}},
		{name: "bad address", in: request{method: "POST", path: "/api/v1/servers", body: map[string]any{"name": "x", "public_ipv4": "::1"}}, status: 422, code: "validation_failed", fields: []string{"public_ipv4:invalid_address"}},
		{name: "taken name", in: request{method: "POST", path: "/api/v1/servers", body: map[string]any{"name": "FRA-1", "public_ipv4": "203.0.113.1"}}, status: 409, code: "already_exists"},
		{name: "limit low", in: request{method: "GET", path: "/api/v1/servers?limit=0"}, status: 422, code: "validation_failed", fields: []string{"limit:too_small"}},
		{name: "limit high", in: request{method: "GET", path: "/api/v1/servers?limit=101"}, status: 422, code: "validation_failed", fields: []string{"limit:too_large"}},
		{name: "limit text", in: request{method: "GET", path: "/api/v1/servers?limit=all"}, status: 422, code: "validation_failed", fields: []string{"limit:invalid_value"}},
		{name: "cursor", in: request{method: "GET", path: "/api/v1/servers?cursor=nonsense"}, status: 400, code: "invalid_cursor"},
		{name: "step", in: request{method: "GET", path: "/api/v1/servers/" + server + "/metrics?step=30"}, status: 422, code: "validation_failed", fields: []string{"step:too_small"}},
		{name: "time", in: request{method: "GET", path: "/api/v1/servers/" + server + "/metrics?from=yesterday"}, status: 422, code: "validation_failed"},
		{name: "range", in: request{method: "GET", path: "/api/v1/servers/" + server + "/metrics?from=2026-12-24T10:00:00Z&to=2026-12-24T09:00:00Z"}, status: 422, code: "validation_failed", fields: []string{"from:invalid_range"}},
		{name: "bad id", in: request{method: "GET", path: "/api/v1/servers/fra-1"}, status: 404, code: "not_found"},
		{name: "unknown id", in: request{method: "GET", path: "/api/v1/servers/" + uuid.NewString()}, status: 404, code: "not_found"},
		{name: "unknown path", in: request{method: "GET", path: "/api/v1/nothing"}, status: 404, code: "not_found"},
		{name: "wrong method", in: request{method: "PUT", path: "/api/v1/servers"}, status: 404, code: "not_found"},
		{name: "outside the API", in: request{method: "GET", path: "/metrics"}, status: 404, code: "not_found"},
	} {
		c.in.cookie = admin
		res := e.do(c.in)
		if res.Code != c.status || res.problem(t).Code != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.name, res.Code, res.Body, c.status, c.code)
			continue
		}
		if c.fields != nil && !slices.Equal(res.fields(t), c.fields) {
			t.Errorf("%s: fields %v, want %v", c.name, res.fields(t), c.fields)
		}
	}

	// Without a session nothing about the request is checked.
	if res := e.do(request{method: "POST", path: "/api/v1/servers", body: "{"}); res.Code != 401 {
		t.Errorf("anonymous: %d", res.Code)
	}

	weak := e.do(request{method: "POST", path: "/api/v1/auth/bootstrap", body: map[string]any{"token": "x", "email": "a@example.com", "display_name": "", "password": "short"}})
	if weak.Code != 422 || !slices.Equal(weak.fields(t), []string{"display_name:too_short", "password:too_short"}) {
		t.Errorf("bootstrap: %d %s", weak.Code, weak.Body)
	}
	if strings.Contains(weak.Body.String(), "\"short\"") {
		t.Errorf("a value was returned: %s", weak.Body)
	}
}

func TestCrossOriginRequests(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signIn("admin@example.com", authz.Admin)
	body := map[string]any{"name": "fra-1", "public_ipv4": "203.0.113.10"}
	for name, headers := range map[string]map[string]string{
		"fetch metadata": {"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		"same site":      {"Sec-Fetch-Site": "same-site", "Origin": "https://other.example.com"},
		"origin only":    {"Origin": "https://evil.example"},
	} {
		res := e.do(request{method: "POST", path: "/api/v1/servers", cookie: admin, body: body, headers: headers})
		if res.Code != 403 || res.problem(t).Code != "cross_origin_request" {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
		login := e.do(request{method: "POST", path: "/api/v1/auth/login", body: map[string]any{"email": "admin@example.com", "password": password}, headers: headers})
		if login.Code != 403 {
			t.Errorf("%s login: %d", name, login.Code)
		}
	}
	safe := e.do(request{method: "GET", path: "/api/v1/servers", cookie: admin, headers: map[string]string{"Sec-Fetch-Site": "cross-site"}})
	if safe.Code != 200 || safe.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("cross origin read: %d, CORS %q", safe.Code, safe.Header().Get("Access-Control-Allow-Origin"))
	}
	own := e.do(request{method: "POST", path: "/api/v1/servers", cookie: admin, body: body,
		headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://forge.example.com"}})
	if own.Code != 201 {
		t.Errorf("the dashboard: %d %s", own.Code, own.Body)
	}
}

func TestServerLifecycle(t *testing.T) {
	e := newEnv(t)
	admin, adminID := e.signIn("admin@example.com", authz.Admin)
	created := e.createServer(admin, "fra-1")
	if created.Server.Status != apiv1.ServerStatusPending || *created.Server.PublicIpv4 != "203.0.113.10" || created.Server.PublicIpv6 != nil ||
		created.Server.AgentVersion != nil || created.Server.Metrics != nil || created.Server.LastSeenAt != nil {
		t.Errorf("server = %+v", created.Server)
	}
	if !strings.HasPrefix(created.Enrollment.Token, "fce_") || len(created.Enrollment.Token) != 47 ||
		!strings.Contains(created.Enrollment.Command, "https://forge.example.com/install/agent.sh") ||
		!strings.Contains(created.Enrollment.Command, "--server forge.example.com:7443 --ca-pin sha256:") ||
		strings.Contains(created.Enrollment.Command, created.Enrollment.Token) {
		t.Errorf("enrollment = %+v", created.Enrollment)
	}
	second := e.createServer(admin, "fra-2")
	third := e.createServer(admin, "fra-3")

	list := decode[apiv1.ServerList](t, e.do(request{method: "GET", path: "/api/v1/servers?limit=2", cookie: admin}))
	if len(list.Items) != 2 || list.Items[0].Id != third.Server.Id || list.Items[1].Id != second.Server.Id || list.NextCursor == nil {
		t.Fatalf("first page = %+v", list)
	}
	res := e.do(request{method: "GET", path: "/api/v1/servers?limit=2&cursor=" + *list.NextCursor, cookie: admin})
	rest := decode[apiv1.ServerList](t, res)
	if len(rest.Items) != 1 || rest.Items[0].Id != created.Server.Id || rest.NextCursor != nil || !strings.Contains(res.Body.String(), `"next_cursor":null`) {
		t.Errorf("second page = %s", res.Body)
	}

	id := created.Server.Id.String()
	patch := func(body string) response {
		return e.do(request{method: "PATCH", path: "/api/v1/servers/" + id, cookie: admin, body: body})
	}
	updated := decode[apiv1.Server](t, patch(`{"name":"ams-1","public_ipv6":"2001:db8::1"}`))
	if updated.Name != "ams-1" || *updated.PublicIpv4 != "203.0.113.10" || *updated.PublicIpv6 != "2001:db8::1" {
		t.Errorf("updated = %+v", updated)
	}
	cleared := decode[apiv1.Server](t, patch(`{"public_ipv4":null}`))
	if cleared.PublicIpv4 != nil || cleared.PublicIpv6 == nil || cleared.Name != "ams-1" {
		t.Errorf("cleared = %+v", cleared)
	}
	if res := patch(`{"public_ipv6":null}`); res.Code != 422 {
		t.Errorf("removing the last address: %d", res.Code)
	}
	if unchanged := decode[apiv1.Server](t, patch(`{}`)); unchanged.PublicIpv6 == nil || unchanged.Name != "ams-1" {
		t.Errorf("unchanged = %+v", unchanged)
	}

	// A heartbeat shows in the details and history.
	now := e.clock.Now()
	if err := e.servers.Heartbeat(t.Context(), created.Server.Id, telemetry.Sample{CPUPercent: 25, MemoryUsedBytes: 1, MemoryTotalBytes: 2, DiskUsedBytes: 3, DiskTotalBytes: 4}); err != nil {
		t.Fatal(err)
	}
	details := decode[apiv1.Server](t, e.do(request{method: "GET", path: "/api/v1/servers/" + id, cookie: admin}))
	if details.Status != apiv1.ServerStatusOnline || details.Metrics == nil || details.Metrics.CpuPercent != 25 || details.LastSeenAt == nil {
		t.Errorf("details = %+v", details)
	}
	e.clock.Advance(time.Minute)
	history := decode[apiv1.ServerMetricList](t, e.do(request{method: "GET", path: "/api/v1/servers/" + id + "/metrics?from=" + url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339)) + "&step=60", cookie: admin}))
	if len(history.Items) != 1 || history.Items[0].DiskTotalBytes != 4 {
		t.Errorf("history = %+v", history)
	}

	e.store.SetApplications(created.Server.Id, 1)
	busy := e.do(request{method: "DELETE", path: "/api/v1/servers/" + id, cookie: admin})
	if busy.Code != 409 || busy.problem(t).Code != "resource_in_use" {
		t.Errorf("delete in use: %d %s", busy.Code, busy.Body)
	}
	revoked := decode[apiv1.Server](t, e.do(request{method: "POST", path: "/api/v1/servers/" + second.Server.Id.String() + "/revoke", cookie: admin}))
	if revoked.Status != apiv1.ServerStatusRevoked {
		t.Errorf("revoked = %+v", revoked)
	}
	renewed := e.do(request{method: "POST", path: "/api/v1/servers/" + second.Server.Id.String() + "/enrollment-tokens", cookie: admin})
	if renewed.Code != 201 || decode[apiv1.Enrollment](t, renewed).Token == second.Enrollment.Token {
		t.Errorf("new token: %d %s", renewed.Code, renewed.Body)
	}

	overview := decode[apiv1.Overview](t, e.do(request{method: "GET", path: "/api/v1/overview", cookie: admin}))
	if s := overview.Servers; s.Total != 3 || s.Online != 1 || s.Revoked != 1 || s.Pending != 1 || s.Offline != 0 {
		t.Errorf("overview = %+v", overview.Servers)
	}
	if res := e.do(request{method: "DELETE", path: "/api/v1/servers/" + third.Server.Id.String(), cookie: admin}); res.Code != 204 {
		t.Errorf("delete: %d", res.Code)
	}
	if res := e.do(request{method: "GET", path: "/api/v1/servers/" + third.Server.Id.String(), cookie: admin}); res.Code != 404 {
		t.Errorf("deleted server: %d", res.Code)
	}

	// Members see only granted servers, in the list and the overview.
	member, memberID := e.signIn("dev@example.com", authz.Member)
	e.store.Grant(created.Server.Id, memberID)
	mine := decode[apiv1.ServerList](t, e.do(request{method: "GET", path: "/api/v1/servers", cookie: member}))
	if len(mine.Items) != 1 || mine.Items[0].Id != created.Server.Id {
		t.Errorf("member list = %+v", mine.Items)
	}
	counts := decode[apiv1.Overview](t, e.do(request{method: "GET", path: "/api/v1/overview", cookie: member}))
	if counts.Servers.Total != 1 {
		t.Errorf("member overview = %+v", counts.Servers)
	}

	if events := e.audit.Find("server.register"); len(events) != 3 || events[0].ActorID.UUID != adminID || events[0].IP.String() != "192.0.2.1" || events[0].RequestID == "" {
		t.Errorf("audit = %+v", events)
	}
	if !slices.Contains(e.observed, "PATCH UpdateServer 200") || !slices.Contains(e.observed, "DELETE DeleteServer 204") {
		t.Errorf("observed = %v", e.observed)
	}
}

func TestRateLimits(t *testing.T) {
	e := newEnv(t)
	login := func(email, remote string) response {
		return e.do(request{method: "POST", path: "/api/v1/auth/login", remote: remote, body: map[string]any{"email": email, "password": password}})
	}
	for i := range loginsPerMinutePerIP {
		if res := login("user"+strconv.Itoa(i)+"@example.com", "198.51.100.1:5000"); res.Code != 401 {
			t.Fatalf("attempt %d: %d", i, res.Code)
		}
	}
	res := login("other@example.com", "198.51.100.1:6000")
	if res.Code != 429 || res.problem(t).Code != "rate_limited" || res.Header().Get("Retry-After") != "6" {
		t.Errorf("per address: %d %s Retry-After %q", res.Code, res.Body, res.Header().Get("Retry-After"))
	}

	// One email address from many places is slowed, not refused.
	var delays []time.Duration
	e.api.sleep = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}
	for i := range loginsPerMinutePerEmail + 2 {
		if res := login("Victim@example.com", "203.0.113."+strconv.Itoa(i)+":1"); res.Code != 401 {
			t.Fatalf("attempt %d: %d", i, res.Code)
		}
	}
	if !slices.Equal(delays, []time.Duration{12 * time.Second, 24 * time.Second}) {
		t.Errorf("delays = %v", delays)
	}
	if res := login("victim@EXAMPLE.com", "203.0.113.99:1"); res.Code != 429 || res.Header().Get("Retry-After") == "" {
		t.Errorf("past the longest delay: %d", res.Code)
	}

	for i := range bootstrapsPerHourPerIP + 1 {
		res := e.do(request{method: "POST", path: "/api/v1/auth/bootstrap", body: map[string]any{"token": "x", "email": "a@example.com", "display_name": "A", "password": password}})
		if want := 401; i == bootstrapsPerHourPerIP {
			if res.Code != 429 {
				t.Errorf("bootstrap %d: %d", i, res.Code)
			}
		} else if res.Code != want {
			t.Errorf("bootstrap %d: %d %s", i, res.Code, res.Body)
		}
	}

	admin, _ := e.signIn("admin@example.com", authz.Admin)
	other, _ := e.signIn("second@example.com", authz.Admin)
	for i := range changesPerMinute + 1 {
		res := e.do(request{method: "POST", path: "/api/v1/servers", cookie: admin, body: map[string]any{"name": "x"}})
		if i < changesPerMinute && res.Code != 422 || i == changesPerMinute && res.Code != 429 {
			t.Fatalf("change %d: %d", i, res.Code)
		}
	}
	if res := e.do(request{method: "GET", path: "/api/v1/servers", cookie: admin}); res.Code != 200 {
		t.Errorf("reads have their own limit: %d", res.Code)
	}
	if res := e.do(request{method: "POST", path: "/api/v1/servers", cookie: other, body: map[string]any{"name": "x"}}); res.Code != 422 {
		t.Errorf("another user: %d", res.Code)
	}
	for i := range readsPerMinute {
		res := e.do(request{method: "GET", path: "/api/v1/auth/me", cookie: other})
		if res.Code != 200 {
			t.Fatalf("read %d: %d", i, res.Code)
		}
	}
	if res := e.do(request{method: "GET", path: "/api/v1/auth/me", cookie: other}); res.Code != 429 {
		t.Errorf("reads: %d", res.Code)
	}
}

func TestClientAddressBehindProxy(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("172.20.0.0/16")}
	})
	for _, c := range []struct{ remote, forwarded, want string }{
		{"172.20.0.2:40000", "203.0.113.7", "203.0.113.7"},
		{"172.20.0.2:40000", "1.1.1.1, 203.0.113.7, 172.20.0.3", "203.0.113.7"},
		{"172.20.0.2:40000", "203.0.113.7, unknown", "172.20.0.2"},
		{"172.20.0.2:40000", "", "172.20.0.2"},
		{"198.51.100.1:40000", "203.0.113.7", "198.51.100.1"},
	} {
		e.do(request{method: "POST", path: "/api/v1/auth/login", remote: c.remote,
			headers: map[string]string{"X-Forwarded-For": c.forwarded},
			body:    map[string]any{"email": "nobody@example.com", "password": password}})
		events := e.audit.Find("session.login")
		if got := events[len(events)-1].IP.String(); got != c.want {
			t.Errorf("%s with %q: %s, want %s", c.remote, c.forwarded, got, c.want)
		}
	}
}

func TestHealthReadinessAndFailures(t *testing.T) {
	var ready error
	e := newEnv(t, func(o *Options) { o.Ready = func(context.Context) error { return ready } })
	if res := e.do(request{method: "GET", path: "/healthz"}); res.Code != 200 || res.Body.String() != "{\"status\":\"ok\"}\n" {
		t.Errorf("healthz: %d %s", res.Code, res.Body)
	}
	if res := e.do(request{method: "GET", path: "/readyz"}); res.Code != 200 {
		t.Errorf("readyz: %d", res.Code)
	}
	ready = errors.New("schema is at version 3")
	res := e.do(request{method: "GET", path: "/readyz"})
	if res.Code != 503 || res.problem(t).Code != "service_unavailable" || strings.Contains(res.Body.String(), "version") {
		t.Errorf("not ready: %d %s", res.Code, res.Body)
	}
	if res := e.do(request{method: "HEAD", path: "/healthz"}); res.Code != 200 {
		t.Errorf("HEAD healthz: %d", res.Code)
	}

	admin, _ := e.signIn("admin@example.com", authz.Admin)
	e.store.Fail(errors.New("secret detail of a broken query"))
	broken := e.do(request{method: "GET", path: "/api/v1/servers", cookie: admin})
	if broken.Code != 500 || broken.problem(t).Code != "internal_error" || strings.Contains(broken.Body.String(), "secret detail") {
		t.Errorf("internal error: %d %s", broken.Code, broken.Body)
	}
	e.store.Fail(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")})
	down := e.do(request{method: "GET", path: "/api/v1/servers", cookie: admin})
	if down.Code != 503 {
		t.Errorf("database down: %d %s", down.Code, down.Body)
	}
	for _, header := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Cache-Control"} {
		if down.Header().Get(header) == "" {
			t.Errorf("no %s header", header)
		}
	}
}

func TestInstallFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"agent.sh":                     "#!/bin/sh\n",
		"forgecloud-agent-linux-arm64": "binary",
		"secret.txt":                   "not for download",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "forgecloud-agent-linux-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(o *Options) { o.InstallDir = dir })
	res := e.do(request{method: "GET", path: "/install/agent.sh"})
	if res.Code != 200 || res.Body.String() != "#!/bin/sh\n" || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/x-shellscript") {
		t.Errorf("agent.sh: %d %q %q", res.Code, res.Body, res.Header().Get("Content-Type"))
	}
	if res := e.do(request{method: "HEAD", path: "/install/forgecloud-agent-linux-arm64"}); res.Code != 200 || res.Header().Get("Content-Length") != "6" {
		t.Errorf("HEAD binary: %d %q", res.Code, res.Header().Get("Content-Length"))
	}
	for _, path := range []string{
		"/install/secret.txt", "/install/forgecloud-agent-linux-amd64", "/install/forgecloud-agent-linux-arm64.sha256",
		"/install/", "/install", "/install/..%2Fsecret.txt",
	} {
		if res := e.do(request{method: "GET", path: path}); res.Code != 404 {
			t.Errorf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	if res := e.do(request{method: "POST", path: "/install/agent.sh"}); res.Code != 404 {
		t.Errorf("POST: %d", res.Code)
	}

	without := newEnv(t)
	if res := without.do(request{method: "GET", path: "/install/agent.sh"}); res.Code != 404 {
		t.Errorf("no directory: %d", res.Code)
	}
}

func TestPanicsAndFallbacks(t *testing.T) {
	var log bytes.Buffer
	e := newEnv(t, func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(&log, nil))
		o.Ready = func(context.Context) error { panic("secret state") }
	})
	res := e.do(request{method: "GET", path: "/readyz"})
	if res.Code != 500 || res.problem(t).Code != "internal_error" || strings.Contains(res.Body.String(), "secret state") {
		t.Errorf("panic: %d %s", res.Code, res.Body)
	}
	if !strings.Contains(log.String(), "secret state") || !strings.Contains(log.String(), `"stack"`) {
		t.Errorf("panic not logged: %s", &log)
	}

	e.do(request{method: "BREW", path: "/coffee"})
	if got := e.observed[len(e.observed)-1]; got != "other other 404" {
		t.Errorf("observed %q", got)
	}

	w := httptest.NewRecorder()
	e.api.badParameter(w, httptest.NewRequest("GET", "/api/v1/servers?limit=x", nil),
		&apiv1.InvalidParamFormatError{ParamName: "limit", Err: errors.New("bad")})
	if w.Code != 422 {
		t.Errorf("bad parameter: %d %s", w.Code, w.Body)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sleep(cancelled, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep: %v", err)
	}
	if err := sleep(t.Context(), time.Millisecond); err != nil {
		t.Errorf("sleep: %v", err)
	}

	handler, err := New(Options{Identity: e.auth, Servers: e.servers, Projects: e.api.projects, Applications: e.api.applications,
		Domains: e.api.domains, Log: e.api.log, Now: e.clock.Now})
	if err != nil || handler == nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := New(Options{}); err == nil {
		t.Error("New without dependencies succeeded")
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://forge.example.com:443": "https://forge.example.com",
		"https://forge.example.com/app": "https://forge.example.com",
		"http://localhost:3000":         "http://localhost:3000",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := origin(u); got != want {
			t.Errorf("origin(%s) = %s, want %s", in, got, want)
		}
	}
}
