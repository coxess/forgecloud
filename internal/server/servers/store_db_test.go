package servers_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
)

// sqlServers is a SQLStore on a throwaway database with one administrator.
type sqlServers struct {
	pool  *pgxpool.Pool
	store *servers.SQLStore
	admin uuid.UUID
	// now has the precision of timestamptz, so that values compare equal.
	now time.Time
}

func newSQLServers(t *testing.T) sqlServers {
	t.Helper()
	pool := dbtest.New(t)
	d := sqlServers{pool: pool, store: servers.NewSQLStore(pool), now: time.Now().UTC().Truncate(time.Microsecond)}
	d.admin = d.user(t, "admin@example.com")
	return d
}

func (d sqlServers) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func (d sqlServers) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (d sqlServers) user(t *testing.T, email string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	d.exec(t, "INSERT INTO users (id, email, display_name, password_hash, instance_role) VALUES ($1, $2, 'U', 'hash', 'member')", id, email)
	return id
}

// project creates a project with one member and grants it the server.
func (d sqlServers) project(t *testing.T, slug string, member, server uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	d.exec(t, "INSERT INTO projects (id, name, slug, created_by) VALUES ($1, $2, $2, $3)", id, slug, d.admin)
	d.exec(t, "INSERT INTO project_members (project_id, user_id, role) VALUES ($1, $2, 'viewer')", id, member)
	d.exec(t, "INSERT INTO project_servers (project_id, server_id, granted_by) VALUES ($1, $2, $3)", id, server, d.admin)
	return id
}

func (d sqlServers) event(action string) audit.Event {
	return audit.New(context.Background(), d.now, action, "server")
}

// rejected violates the outcome constraint, so writing it fails.
func (d sqlServers) rejected() audit.Event {
	e := d.event("test.rejected")
	e.Outcome = "unknown"
	return e
}

func (d sqlServers) audited(t *testing.T, e audit.Event) bool {
	t.Helper()
	return d.count(t, "SELECT count(*) FROM audit_events WHERE id = $1", e.ID) == 1
}

func (d sqlServers) newServer(name string) servers.Server {
	return servers.Server{ID: uuid.Must(uuid.NewV7()), Name: name, PublicIPv4: netip.MustParseAddr("203.0.113.10"), CreatedBy: d.admin}
}

func (d sqlServers) newToken(server uuid.UUID) servers.EnrollmentToken {
	id := uuid.Must(uuid.NewV7())
	return servers.EnrollmentToken{
		ID: id, ServerID: server, Hash: secrets.HashToken(id.String()),
		ExpiresAt: d.now.Add(servers.EnrollmentTokenLifetime), CreatedBy: d.admin,
	}
}

func (d sqlServers) create(t *testing.T, name string) (servers.Server, servers.EnrollmentToken) {
	t.Helper()
	server := d.newServer(name)
	token := d.newToken(server.ID)
	created, err := d.store.Create(t.Context(), server, token, d.event("server.register"))
	if err != nil {
		t.Fatal(err)
	}
	return created, token
}

func (d sqlServers) certificate(server uuid.UUID, notAfter time.Time) servers.Certificate {
	serial := uuid.NewString()
	return servers.Certificate{Serial: serial, ServerID: server, PublicKeySHA256: secrets.HashToken(serial), NotAfter: notAfter}
}

func (d sqlServers) enrollment(token servers.EnrollmentToken) servers.Enrollment {
	return servers.Enrollment{
		TokenHash:   token.Hash,
		Now:         d.now,
		Certificate: d.certificate(token.ServerID, d.now.Add(90*24*time.Hour)),
		Agent:       servers.AgentInfo{Version: "1.0.0", Host: servers.HostInfo{Hostname: "host", CPUCount: 4}},
	}
}

func (d sqlServers) enroll(t *testing.T, token servers.EnrollmentToken) servers.Certificate {
	t.Helper()
	e := d.enrollment(token)
	if err := d.store.Enroll(t.Context(), e, d.event("server.enroll")); err != nil {
		t.Fatal(err)
	}
	return e.Certificate
}

func (d sqlServers) get(t *testing.T, id uuid.UUID) servers.Server {
	t.Helper()
	s, err := d.store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (d sqlServers) revoked(t *testing.T, serial string) bool {
	t.Helper()
	status, err := d.store.CertificateStatus(t.Context(), serial)
	if err != nil {
		t.Fatal(err)
	}
	return status.Revoked
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestSQLCreateAndGet(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server := d.newServer("fra-1")
	server.PublicIPv6 = netip.MustParseAddr("2001:db8::1")
	token := d.newToken(server.ID)
	event := d.event("server.register")
	created, err := d.store.Create(ctx, server, token, event)
	if err != nil {
		t.Fatal(err)
	}
	got := d.get(t, server.ID)
	for _, s := range []servers.Server{created, got} {
		if s.ID != server.ID || s.Name != "fra-1" || s.PublicIPv4 != server.PublicIPv4 || s.PublicIPv6 != server.PublicIPv6 ||
			s.Status != servers.Pending || s.AgentVersion != "" || s.LastSeenAt != nil || s.RoutesGeneration != 0 ||
			s.RoutesAppliedGeneration != 0 || s.RoutesError != "" || s.CreatedBy != d.admin || s.CreatedAt.IsZero() {
			t.Errorf("server %+v", s)
		}
	}
	if !d.audited(t, event) {
		t.Error("not audited")
	}
	if id, err := d.store.FindEnrollmentToken(ctx, token.Hash, d.now); err != nil || id != server.ID {
		t.Errorf("token: %v %v", id, err)
	}
	if _, err := d.store.Get(ctx, uuid.Must(uuid.NewV7())); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("unknown server: %v", err)
	}

	// One address is enough, none is refused.
	v6 := d.newServer("v6")
	v6.PublicIPv4, v6.PublicIPv6 = netip.Addr{}, netip.MustParseAddr("2001:db8::2")
	if _, err := d.store.Create(ctx, v6, d.newToken(v6.ID), d.event("server.register")); err != nil {
		t.Fatal(err)
	}
	if s := d.get(t, v6.ID); s.PublicIPv4.IsValid() || s.PublicIPv6 != v6.PublicIPv6 {
		t.Errorf("v6 only %+v", s)
	}
	none := d.newServer("none")
	none.PublicIPv4 = netip.Addr{}
	if _, err := d.store.Create(ctx, none, d.newToken(none.ID), d.event("server.register")); sqlState(err) != "23514" {
		t.Errorf("no address: %v", err)
	}

	// A refused audit event or token leaves no server behind.
	for name, c := range map[string]struct {
		hash  []byte
		event audit.Event
		state string
	}{
		"audit": {secrets.HashToken("x"), d.rejected(), "23514"},
		"token": {token.Hash, d.event("server.register"), "23505"},
	} {
		s := d.newServer(name)
		tok := d.newToken(s.ID)
		tok.Hash = c.hash
		if _, err := d.store.Create(ctx, s, tok, c.event); sqlState(err) != c.state {
			t.Errorf("%s: %v", name, err)
		}
		if d.count(t, "SELECT count(*) FROM servers WHERE id = $1", s.ID) != 0 || d.audited(t, c.event) {
			t.Errorf("%s: rows left behind", name)
		}
	}
}

func TestSQLNamesAreUniqueAmongLiveServers(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	first, _ := d.create(t, "Fra")
	second, _ := d.create(t, "ams")

	dup := d.newServer("fRA")
	event := d.event("server.register")
	if _, err := d.store.Create(ctx, dup, d.newToken(dup.ID), event); !errors.Is(err, servers.ErrNameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	rename := d.event("server.update")
	_, err := d.store.Update(ctx, second.ID, func(s *servers.Server) (audit.Event, error) {
		s.Name = "FRA"
		return rename, nil
	})
	if !errors.Is(err, servers.ErrNameTaken) {
		t.Fatalf("rename: %v", err)
	}
	if d.audited(t, event) || d.audited(t, rename) || d.get(t, second.ID).Name != "ams" {
		t.Error("a refused change left traces")
	}

	if err := d.store.Delete(ctx, first.ID, d.now, d.event("server.delete")); err != nil {
		t.Fatal(err)
	}
	d.create(t, "fra")
}

func TestSQLUpdate(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, _ := d.create(t, "fra")
	v6 := netip.MustParseAddr("2001:db8::9")
	change := func(s *servers.Server) {
		s.Name, s.PublicIPv4, s.PublicIPv6 = "ber", netip.Addr{}, v6
	}
	event := d.event("server.update")
	got, err := d.store.Update(ctx, server.ID, func(s *servers.Server) (audit.Event, error) {
		if s.Name != "fra" {
			t.Errorf("apply saw %+v", s)
		}
		change(s)
		return event, nil
	})
	if err != nil || got.Name != "ber" || got.PublicIPv4.IsValid() || got.PublicIPv6 != v6 || !d.audited(t, event) {
		t.Fatalf("update: %+v %v", got, err)
	}

	refused := errors.New("refused")
	_, err = d.store.Update(ctx, server.ID, func(s *servers.Server) (audit.Event, error) {
		s.Name = "other"
		return audit.Event{}, refused
	})
	if !errors.Is(err, refused) {
		t.Errorf("apply error: %v", err)
	}
	_, err = d.store.Update(ctx, server.ID, func(s *servers.Server) (audit.Event, error) {
		s.Name = "other"
		return d.rejected(), nil
	})
	if sqlState(err) != "23514" {
		t.Errorf("refused event: %v", err)
	}
	if d.get(t, server.ID).Name != "ber" {
		t.Error("a failed update changed the server")
	}
	_, err = d.store.Update(ctx, uuid.Must(uuid.NewV7()), func(*servers.Server) (audit.Event, error) {
		t.Error("apply ran for an unknown server")
		return audit.Event{}, refused
	})
	if !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("unknown server: %v", err)
	}
}

func TestSQLMemberVisibilityListingAndCounts(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	member, stranger := d.user(t, "m@example.com"), d.user(t, "s@example.com")
	a, _ := d.create(t, "a")
	b, _ := d.create(t, "b")
	c, _ := d.create(t, "c")
	first := d.project(t, "first", member, a.ID)
	// A second grant of the same server must not duplicate it.
	d.project(t, "second", member, a.ID)
	third := d.project(t, "third", member, c.ID)
	if _, err := d.store.Revoke(ctx, c.ID, d.now, d.event("server.revoke")); err != nil {
		t.Fatal(err)
	}

	check := func(step string, user uuid.UUID, want ...uuid.UUID) {
		t.Helper()
		list, err := d.store.List(ctx, servers.ListFilter{Member: user, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var ids []uuid.UUID
		for _, s := range list {
			ids = append(ids, s.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: listed %v, want %v", step, ids, want)
		}
		counts, err := d.store.CountByStatus(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, n := range counts {
			total += n
		}
		if total != len(want) {
			t.Errorf("%s: counts %v, want %d", step, counts, len(want))
		}
		if user == uuid.Nil {
			return
		}
		for _, id := range []uuid.UUID{a.ID, b.ID, c.ID} {
			got, err := d.store.Granted(ctx, id, user)
			if err != nil || got != slices.Contains(want, id) {
				t.Errorf("%s: granted %v = %v, %v", step, id, got, err)
			}
		}
	}
	check("admin", uuid.Nil, c.ID, b.ID, a.ID)
	check("member", member, c.ID, a.ID)
	check("stranger", stranger)
	counts, err := d.store.CountByStatus(ctx, uuid.Nil)
	if err != nil || counts[servers.Pending] != 2 || counts[servers.Revoked] != 1 {
		t.Errorf("counts %v %v", counts, err)
	}

	page, err := d.store.List(ctx, servers.ListFilter{Limit: 2})
	if err != nil || len(page) != 2 || page[1].ID != b.ID {
		t.Fatalf("first page %+v %v", page, err)
	}
	page, err = d.store.List(ctx, servers.ListFilter{Before: b.ID, Limit: 2})
	if err != nil || len(page) != 1 || page[0].ID != a.ID {
		t.Errorf("second page %+v %v", page, err)
	}
	page, err = d.store.List(ctx, servers.ListFilter{Member: member, Before: c.ID, Limit: 2})
	if err != nil || len(page) != 1 || page[0].ID != a.ID {
		t.Errorf("member page %+v %v", page, err)
	}

	d.exec(t, "UPDATE project_servers SET revoked_at = now() WHERE project_id = $1", third)
	check("revoked grant", member, a.ID)
	d.exec(t, "UPDATE projects SET deleted_at = now() WHERE id = $1", first)
	check("one deleted project", member, a.ID)
	d.exec(t, "UPDATE projects SET deleted_at = now()")
	check("deleted projects", member)
}

func TestSQLDelete(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, token := d.create(t, "fra")
	cert := d.enroll(t, token)
	spare := d.newToken(server.ID)
	if err := d.store.ReplaceEnrollmentToken(ctx, spare, d.event("token")); err != nil {
		t.Fatal(err)
	}
	project := d.project(t, "p", d.user(t, "m@example.com"), server.ID)
	app := uuid.Must(uuid.NewV7())
	d.exec(t, `INSERT INTO applications (id, project_id, server_id, name, slug, git_url, git_branch, container_port)
		VALUES ($1, $2, $3, 'app', 'app', 'https://example.com/r.git', 'main', 80)`, app, project, server.ID)

	refused := func(step string) {
		t.Helper()
		event := d.event("server.delete")
		if err := d.store.Delete(ctx, server.ID, d.now, event); !errors.Is(err, servers.ErrInUse) {
			t.Fatalf("%s: %v", step, err)
		}
		if d.audited(t, event) || d.revoked(t, cert.Serial) {
			t.Errorf("%s: a refused delete changed something", step)
		}
	}
	refused("live application")
	d.exec(t, "UPDATE applications SET deleted_at = now() WHERE id = $1", app)
	refused("removal not confirmed")
	d.exec(t, `INSERT INTO jobs (server_id, application_id, type, status, not_after)
		VALUES ($1, $2, 'remove_application', 'failed', now())`, server.ID, app)
	refused("removal failed")
	d.exec(t, "UPDATE jobs SET status = 'succeeded' WHERE application_id = $1", app)

	if err := d.store.Delete(ctx, server.ID, d.now, d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if d.get(t, server.ID).Status == servers.Revoked || d.revoked(t, cert.Serial) {
		t.Fatal("delete without audit changed the server")
	}

	event := d.event("server.delete")
	if err := d.store.Delete(ctx, server.ID, d.now, event); err != nil {
		t.Fatal(err)
	}
	if !d.audited(t, event) {
		t.Error("not audited")
	}
	if _, err := d.store.Get(ctx, server.ID); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("deleted server: %v", err)
	}
	status, err := d.store.CertificateStatus(ctx, cert.Serial)
	if err != nil || !status.Revoked || !status.ServerDeleted || status.ServerStatus != servers.Revoked {
		t.Errorf("certificate %+v %v", status, err)
	}
	if d.count(t, "SELECT count(*) FROM server_enrollment_tokens WHERE used_at IS NULL") != 0 {
		t.Error("unused tokens survived")
	}
	if d.count(t, "SELECT count(*) FROM project_servers WHERE revoked_at = $1", d.now) != 1 {
		t.Error("the grant was not withdrawn")
	}
	if err := d.store.Delete(ctx, server.ID, d.now, d.event("server.delete")); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if err := d.store.Heartbeat(ctx, server.ID, d.now); !errors.Is(err, servers.ErrRevoked) {
		t.Errorf("heartbeat: %v", err)
	}
	if err := d.store.Connected(ctx, server.ID, servers.AgentInfo{}, 0, d.now); !errors.Is(err, servers.ErrRevoked) {
		t.Errorf("connected: %v", err)
	}
	if err := d.store.AddCertificate(ctx, d.certificate(server.ID, d.now), d.event("renew")); !errors.Is(err, servers.ErrRevoked) {
		t.Errorf("renew: %v", err)
	}
}

func TestSQLRevokeAndEnrollAgain(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, token := d.create(t, "fra")
	cert := d.enroll(t, token)
	spare := d.newToken(server.ID)
	if err := d.store.ReplaceEnrollmentToken(ctx, spare, d.event("token")); err != nil {
		t.Fatal(err)
	}

	if _, err := d.store.Revoke(ctx, server.ID, d.now, d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if d.revoked(t, cert.Serial) || d.get(t, server.ID).Status != servers.Pending {
		t.Fatal("revoke without audit changed the server")
	}
	if _, err := d.store.FindEnrollmentToken(ctx, spare.Hash, d.now); err != nil {
		t.Fatalf("token removed without audit: %v", err)
	}

	event := d.event("server.revoke")
	got, err := d.store.Revoke(ctx, server.ID, d.now, event)
	if err != nil || got.Status != servers.Revoked || !d.audited(t, event) {
		t.Fatalf("revoke: %+v %v", got, err)
	}
	if !d.revoked(t, cert.Serial) {
		t.Error("certificate not revoked")
	}
	if _, err := d.store.FindEnrollmentToken(ctx, spare.Hash, d.now); !errors.Is(err, servers.ErrInvalidToken) {
		t.Errorf("unused token: %v", err)
	}
	if err := d.store.Enroll(ctx, d.enrollment(spare), d.event("server.enroll")); !errors.Is(err, servers.ErrInvalidToken) {
		t.Errorf("enrol with a removed token: %v", err)
	}
	if err := d.store.Heartbeat(ctx, server.ID, d.now); !errors.Is(err, servers.ErrRevoked) {
		t.Errorf("heartbeat: %v", err)
	}
	if err := d.store.Connected(ctx, server.ID, servers.AgentInfo{}, 0, d.now); !errors.Is(err, servers.ErrRevoked) {
		t.Errorf("connected: %v", err)
	}
	renew := d.event("renew")
	if err := d.store.AddCertificate(ctx, d.certificate(server.ID, d.now), renew); !errors.Is(err, servers.ErrRevoked) || d.audited(t, renew) {
		t.Errorf("renew: %v", err)
	}
	if _, err := d.store.Revoke(ctx, uuid.Must(uuid.NewV7()), d.now, d.event("server.revoke")); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("unknown server: %v", err)
	}

	again := d.newToken(server.ID)
	if err := d.store.ReplaceEnrollmentToken(ctx, again, d.event("token")); err != nil {
		t.Fatal(err)
	}
	fresh := d.enroll(t, again)
	if d.revoked(t, fresh.Serial) || !d.revoked(t, cert.Serial) || d.get(t, server.ID).Status != servers.Pending {
		t.Error("enrolling again did not restore the server with only the new certificate")
	}
}

func TestSQLEnrollmentTokens(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, first := d.create(t, "fra")
	other, otherToken := d.create(t, "ams")

	second := d.newToken(server.ID)
	if err := d.store.ReplaceEnrollmentToken(ctx, second, d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if _, err := d.store.FindEnrollmentToken(ctx, first.Hash, d.now); err != nil {
		t.Fatalf("token replaced without audit: %v", err)
	}
	if err := d.store.ReplaceEnrollmentToken(ctx, second, d.event("token")); err != nil {
		t.Fatal(err)
	}
	if err := d.store.ReplaceEnrollmentToken(ctx, d.newToken(uuid.Must(uuid.NewV7())), d.event("token")); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("unknown server: %v", err)
	}
	if id, err := d.store.FindEnrollmentToken(ctx, otherToken.Hash, d.now); err != nil || id != other.ID {
		t.Errorf("another server lost its token: %v %v", id, err)
	}

	find := func(hash []byte, now time.Time) error {
		_, err := d.store.FindEnrollmentToken(ctx, hash, now)
		return err
	}
	for name, err := range map[string]error{
		"replaced":  find(first.Hash, d.now),
		"unknown":   find(secrets.HashToken("unknown"), d.now),
		"at expiry": find(second.Hash, second.ExpiresAt),
	} {
		if !errors.Is(err, servers.ErrInvalidToken) {
			t.Errorf("%s: %v", name, err)
		}
	}

	expired := d.enrollment(second)
	expired.Now = second.ExpiresAt
	foreign := d.enrollment(second)
	foreign.Certificate.ServerID = other.ID
	unknown := d.enrollment(second)
	unknown.Certificate.ServerID = uuid.Must(uuid.NewV7())
	for name, e := range map[string]servers.Enrollment{"expired": expired, "foreign": foreign, "unknown server": unknown} {
		event := d.event("server.enroll")
		if err := d.store.Enroll(ctx, e, event); !errors.Is(err, servers.ErrInvalidToken) {
			t.Errorf("%s: %v", name, err)
		}
		if d.audited(t, event) {
			t.Errorf("%s: audited", name)
		}
	}
	// A failure after the token was consumed gives it back.
	if err := d.store.Enroll(ctx, d.enrollment(second), d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if d.count(t, "SELECT count(*) FROM agent_certificates") != 0 ||
		d.count(t, "SELECT count(*) FROM server_enrollment_tokens WHERE used_at IS NOT NULL") != 0 {
		t.Fatal("failed enrolments left changes")
	}

	e := d.enrollment(second)
	e.Now = second.ExpiresAt.Add(-time.Microsecond)
	event := d.event("server.enroll")
	if err := d.store.Enroll(ctx, e, event); err != nil {
		t.Fatal(err)
	}
	if got := d.get(t, server.ID); got.AgentVersion != "1.0.0" || got.Status != servers.Pending || !d.audited(t, event) {
		t.Errorf("enrolled %+v", got)
	}
	if d.count(t, "SELECT count(*) FROM servers WHERE id = $1 AND host_info->>'hostname' = 'host' AND (host_info->>'cpu_count')::int = 4", server.ID) != 1 {
		t.Error("host information not stored")
	}
	if err := d.store.Enroll(ctx, d.enrollment(second), d.event("server.enroll")); !errors.Is(err, servers.ErrInvalidToken) {
		t.Errorf("second use: %v", err)
	}
	if err := find(second.Hash, d.now); !errors.Is(err, servers.ErrInvalidToken) {
		t.Errorf("used token: %v", err)
	}

	// Purge removes only tokens that expired before the cutoff.
	if err := d.store.PurgeEnrollmentTokens(ctx, second.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if n := d.count(t, "SELECT count(*) FROM server_enrollment_tokens"); n != 2 {
		t.Errorf("%d tokens before expiry", n)
	}
	if err := d.store.PurgeEnrollmentTokens(ctx, second.ExpiresAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := d.count(t, "SELECT count(*) FROM server_enrollment_tokens"); n != 0 {
		t.Errorf("%d tokens after expiry", n)
	}
}

func TestSQLEnrollConcurrentlySucceedsOnce(t *testing.T) {
	d := newSQLServers(t)
	_, token := d.create(t, "fra")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	// Hold the server row until every call is blocked on it. Dedicated
	// connections leave the whole pool to the calls.
	connect := func() *pgx.Conn {
		conn, err := pgx.ConnectConfig(ctx, d.pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	holder, monitor := connect(), connect()
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM servers FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	n := min(4, int(d.pool.Config().MaxConns))
	errs := make([]error, n)
	var calls sync.WaitGroup
	for i := range n {
		e, event := d.enrollment(token), d.event("server.enroll")
		calls.Go(func() { errs[i] = d.store.Enroll(ctx, e, event) })
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked int
		err := monitor.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&blocked)
		if err == nil && blocked >= n {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Errorf("%d of %d calls blocked: %v", blocked, n, err)
			break
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Error(err)
	}
	calls.Wait()

	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, servers.ErrInvalidToken):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d enrolments succeeded, want 1", succeeded)
	}
	if c, a := d.count(t, "SELECT count(*) FROM agent_certificates"), d.count(t, "SELECT count(*) FROM audit_events WHERE action = 'server.enroll'"); c != 1 || a != 1 {
		t.Errorf("%d certificates, %d events", c, a)
	}
}

func TestSQLCertificates(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, token := d.create(t, "fra")
	live := func(now time.Time) bool {
		t.Helper()
		ok, err := d.store.HasLiveCertificates(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if live(d.now) {
		t.Error("live certificates before enrolment")
	}
	if _, err := d.store.CertificateStatus(ctx, "unknown"); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("unknown serial: %v", err)
	}
	old := d.enroll(t, token)
	status, err := d.store.CertificateStatus(ctx, old.Serial)
	if err != nil || status != (servers.CertificateStatus{ServerID: server.ID, ServerStatus: servers.Pending}) {
		t.Errorf("status %+v %v", status, err)
	}

	renewed := d.certificate(server.ID, old.NotAfter.Add(time.Hour))
	if err := d.store.AddCertificate(ctx, renewed, d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if _, err := d.store.CertificateStatus(ctx, renewed.Serial); !errors.Is(err, servers.ErrNotFound) {
		t.Errorf("certificate without audit: %v", err)
	}
	event := d.event("renew")
	if err := d.store.AddCertificate(ctx, renewed, event); err != nil || !d.audited(t, event) {
		t.Fatalf("renew: %v", err)
	}
	if d.revoked(t, old.Serial) || d.revoked(t, renewed.Serial) {
		t.Error("renewal revoked a certificate")
	}
	if err := d.store.AddCertificate(ctx, renewed, d.event("renew")); sqlState(err) != "23505" {
		t.Errorf("duplicate serial: %v", err)
	}
	if !live(d.now) || live(renewed.NotAfter) {
		t.Error("liveness does not follow expiry")
	}

	// The newest certificate decides whether a server is expiring.
	if got, err := d.store.Expiring(ctx, renewed.NotAfter); err != nil || len(got) != 0 {
		t.Errorf("not yet expiring: %v %v", got, err)
	}
	got, err := d.store.Expiring(ctx, renewed.NotAfter.Add(time.Second))
	if err != nil || len(got) != 1 || got[0].ServerID != server.ID || !got[0].NotAfter.Equal(renewed.NotAfter) {
		t.Errorf("expiring %v %v", got, err)
	}
	if _, err := d.store.Revoke(ctx, server.ID, d.now, d.event("server.revoke")); err != nil {
		t.Fatal(err)
	}
	if got, err := d.store.Expiring(ctx, renewed.NotAfter.Add(time.Second)); err != nil || len(got) != 0 {
		t.Errorf("revoked server expiring: %v %v", got, err)
	}
	if live(d.now) {
		t.Error("live certificates after revocation")
	}
}

func TestSQLAgentStatus(t *testing.T) {
	d := newSQLServers(t)
	ctx := t.Context()
	server, _ := d.create(t, "fra")
	quiet, _ := d.create(t, "ams")

	info := servers.AgentInfo{Version: "2.0.0", Host: servers.HostInfo{OS: "linux"}}
	if err := d.store.Connected(ctx, server.ID, info, 3, d.now); err != nil {
		t.Fatal(err)
	}
	got := d.get(t, server.ID)
	if got.Status != servers.Online || got.AgentVersion != "2.0.0" || got.RoutesAppliedGeneration != 3 ||
		got.LastSeenAt == nil || !got.LastSeenAt.Equal(d.now) {
		t.Errorf("connected %+v", got)
	}
	if d.count(t, "SELECT count(*) FROM servers WHERE id = $1 AND host_info->>'os' = 'linux'", server.ID) != 1 {
		t.Error("host information not stored")
	}

	if err := d.store.RoutesApplied(ctx, server.ID, 7, "bad route"); err != nil {
		t.Fatal(err)
	}
	if got := d.get(t, server.ID); got.RoutesAppliedGeneration != 7 || got.RoutesError != "bad route" {
		t.Errorf("routes %+v", got)
	}
	if err := d.store.RoutesApplied(ctx, server.ID, 8, ""); err != nil {
		t.Fatal(err)
	}
	if d.count(t, "SELECT count(*) FROM servers WHERE id = $1 AND routes_error IS NULL", server.ID) != 1 {
		t.Error("the error was not cleared")
	}

	if ids, err := d.store.MarkSilentOffline(ctx, d.now); err != nil || len(ids) != 0 {
		t.Errorf("heard at the cutoff: %v %v", ids, err)
	}
	ids, err := d.store.MarkSilentOffline(ctx, d.now.Add(time.Second))
	if err != nil || !slices.Equal(ids, []uuid.UUID{server.ID}) {
		t.Fatalf("silent: %v %v", ids, err)
	}
	if d.get(t, server.ID).Status != servers.Offline || d.get(t, quiet.ID).Status != servers.Pending {
		t.Error("wrong states")
	}
	later := d.now.Add(time.Minute)
	if err := d.store.Heartbeat(ctx, server.ID, later); err != nil {
		t.Fatal(err)
	}
	if got := d.get(t, server.ID); got.Status != servers.Online || !got.LastSeenAt.Equal(later) {
		t.Errorf("heartbeat %+v", got)
	}
}
