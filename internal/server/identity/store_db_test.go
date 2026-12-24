package identity_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/database/dbtest"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/secrets"
)

// sqlIdentity is a SQLStore on a throwaway database.
type sqlIdentity struct {
	pool  *pgxpool.Pool
	store *identity.SQLStore
	// now has the precision of timestamptz, so that values compare equal.
	now time.Time
}

func newSQLIdentity(t *testing.T) sqlIdentity {
	t.Helper()
	pool := dbtest.New(t)
	return sqlIdentity{pool: pool, store: identity.NewSQLStore(pool), now: time.Now().UTC().Truncate(time.Microsecond)}
}

func (d sqlIdentity) event(action string) audit.Event {
	return audit.New(context.Background(), d.now, action, "user")
}

// rejected violates the outcome constraint, so writing it fails.
func (d sqlIdentity) rejected() audit.Event {
	e := d.event("test.rejected")
	e.Outcome = "unknown"
	return e
}

func (d sqlIdentity) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func (d sqlIdentity) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// audited is how many of the events were stored.
func (d sqlIdentity) audited(t *testing.T, events ...audit.Event) int {
	t.Helper()
	n := 0
	for _, e := range events {
		n += d.count(t, "SELECT count(*) FROM audit_events WHERE id = $1", e.ID)
	}
	return n
}

func (d sqlIdentity) newUser(email string) identity.NewUser {
	return identity.NewUser{ID: uuid.Must(uuid.NewV7()), Email: email, DisplayName: "Ada", PasswordHash: "hash", InstanceRole: authz.Admin}
}

func (d sqlIdentity) newSession(userID uuid.UUID) identity.NewSession {
	id := uuid.Must(uuid.NewV7())
	return identity.NewSession{
		ID:        id,
		UserID:    userID,
		TokenHash: secrets.HashToken(id.String()),
		IP:        netip.MustParseAddr("203.0.113.7"),
		UserAgent: "test agent",
		CreatedAt: d.now,
		ExpiresAt: d.now.Add(identity.SessionLifetime),
	}
}

func (d sqlIdentity) bootstrapToken(t *testing.T, token string, expires time.Time) []byte {
	t.Helper()
	hash := secrets.HashToken(token)
	if err := d.store.CreateBootstrapToken(t.Context(), uuid.Must(uuid.NewV7()), hash, expires, d.event("bootstrap_token.create")); err != nil {
		t.Fatal(err)
	}
	return hash
}

// addToken stores a token directly, for what the store cannot create yet.
func (d sqlIdentity) addToken(t *testing.T, purpose, token string, expires time.Time) []byte {
	t.Helper()
	hash := secrets.HashToken(token)
	d.exec(t, "INSERT INTO user_tokens (purpose, token_hash, expires_at) VALUES ($1, $2, $3)", purpose, hash, expires)
	return hash
}

// admin bootstraps the first administrator.
func (d sqlIdentity) admin(t *testing.T) identity.NewUser {
	t.Helper()
	hash := d.bootstrapToken(t, "admin", d.now.Add(identity.BootstrapTokenLifetime))
	user := d.newUser("Ada@Example.com")
	if err := d.store.Bootstrap(t.Context(), hash, d.now, user, d.newSession(user.ID), d.event("user.bootstrap")); err != nil {
		t.Fatal(err)
	}
	return user
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// race makes n calls while the lock taken by gate is held, waits until all of
// them are blocked in the database and then releases them together.
func race(t *testing.T, pool *pgxpool.Pool, n int, gate string, call func(ctx context.Context, i int) error) []error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// Dedicated connections leave the whole pool to the calls.
	connect := func() *pgx.Conn {
		conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	holder := connect()
	defer holder.Close(context.WithoutCancel(ctx))
	monitor := connect()
	defer monitor.Close(context.WithoutCancel(ctx))
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, gate); err != nil {
		t.Fatal(err)
	}

	n = min(n, int(pool.Config().MaxConns))
	errs := make([]error, n)
	var calls sync.WaitGroup
	for i := range n {
		calls.Go(func() { errs[i] = call(ctx, i) })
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
	return errs
}

func TestSQLBootstrapCreatesTheFirstAdministrator(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	if n, err := d.store.CountUsers(ctx); err != nil || n != 0 {
		t.Fatalf("empty database: %d users, %v", n, err)
	}

	tokenID := uuid.Must(uuid.NewV7())
	first := secrets.HashToken("first")
	expires := d.now.Add(identity.BootstrapTokenLifetime)
	created := d.event("bootstrap_token.create")
	if err := d.store.CreateBootstrapToken(ctx, tokenID, first, expires, created); err != nil {
		t.Fatal(err)
	}
	var (
		id                uuid.UUID
		purpose           string
		role, email       *string
		userID, createdBy uuid.NullUUID
		usedAt            *time.Time
		expiresAt         time.Time
	)
	err := d.pool.QueryRow(ctx, `SELECT id, purpose, instance_role, email, user_id, created_by, used_at, expires_at
		FROM user_tokens WHERE token_hash = $1`, first).Scan(&id, &purpose, &role, &email, &userID, &createdBy, &usedAt, &expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if id != tokenID || purpose != "bootstrap" || role == nil || *role != "admin" || email != nil ||
		userID.Valid || createdBy.Valid || usedAt != nil || !expiresAt.Equal(expires) {
		t.Errorf("token %v %q role %v email %v user %v by %v used %v expires %v", id, purpose, role, email, userID, createdBy, usedAt, expiresAt)
	}
	if d.audited(t, created) != 1 {
		t.Error("the token was not audited")
	}

	// A new token replaces the unused one.
	second := d.bootstrapToken(t, "second", expires)
	if n := d.count(t, "SELECT count(*) FROM user_tokens"); n != 1 {
		t.Fatalf("%d tokens, want 1", n)
	}
	user := d.newUser("Ada@Example.com")
	session := d.newSession(user.ID)
	events := []audit.Event{d.event("user.bootstrap"), d.event("session.login")}
	err = d.store.Bootstrap(ctx, first, d.now, user, session, events...)
	if !errors.Is(err, identity.ErrInvalidToken) {
		t.Fatalf("replaced token: %v", err)
	}
	if d.count(t, "SELECT count(*) FROM users") != 0 || d.count(t, "SELECT count(*) FROM sessions") != 0 || d.audited(t, events...) != 0 {
		t.Fatal("a refused bootstrap left rows behind")
	}

	// Success removes other unused bootstrap tokens, but no other kind.
	d.addToken(t, "bootstrap", "other", expires)
	d.addToken(t, "invitation", "invite", expires)
	if err := d.store.Bootstrap(ctx, second, d.now, user, session, events...); err != nil {
		t.Fatal(err)
	}
	if n, err := d.store.CountUsers(ctx); err != nil || n != 1 {
		t.Fatalf("%d users, %v", n, err)
	}
	if d.count(t, `SELECT count(*) FROM users WHERE id = $1 AND email = 'Ada@Example.com' AND display_name = 'Ada'
		AND password_hash = 'hash' AND instance_role = 'admin' AND disabled_at IS NULL`, user.ID) != 1 {
		t.Error("the administrator was not stored as given")
	}
	if d.count(t, "SELECT count(*) FROM user_tokens WHERE token_hash = $1 AND used_at = $2", second, d.now) != 1 {
		t.Error("the token is not marked used")
	}
	if d.count(t, "SELECT count(*) FROM user_tokens WHERE purpose = 'bootstrap'") != 1 ||
		d.count(t, "SELECT count(*) FROM user_tokens WHERE purpose = 'invitation'") != 1 {
		t.Error("the wrong tokens were removed")
	}
	got, err := d.store.SessionByTokenHash(ctx, session.TokenHash)
	if err != nil || got.ID != session.ID || got.User.ID != user.ID {
		t.Errorf("session %+v %v", got, err)
	}
	if d.audited(t, events...) != len(events) {
		t.Error("not every event was stored")
	}

	// Nothing more is possible once a user exists.
	again := d.event("bootstrap_token.create")
	third := secrets.HashToken("third")
	err = d.store.CreateBootstrapToken(ctx, uuid.Must(uuid.NewV7()), third, expires, again)
	if !errors.Is(err, identity.ErrAlreadyBootstrapped) {
		t.Errorf("new token: %v", err)
	}
	if d.audited(t, again) != 0 || d.count(t, "SELECT count(*) FROM user_tokens WHERE token_hash = $1", third) != 0 {
		t.Error("a refused token left rows behind")
	}
	eve := d.newUser("eve@example.com")
	err = d.store.Bootstrap(ctx, second, d.now, eve, d.newSession(eve.ID), d.event("user.bootstrap"))
	if !errors.Is(err, identity.ErrAlreadyBootstrapped) {
		t.Errorf("second bootstrap: %v", err)
	}
}

func TestSQLBootstrapTokenExpiresAndWorksOnce(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	expires := d.now.Add(identity.BootstrapTokenLifetime)
	hash := d.bootstrapToken(t, "token", expires)
	invite := d.addToken(t, "invitation", "invite", expires)
	user := d.newUser("ada@example.com")

	refused := []struct {
		name string
		hash []byte
		now  time.Time
	}{
		{"at expiry", hash, expires},
		{"after expiry", hash, expires.Add(time.Second)},
		{"another purpose", invite, d.now},
		{"unknown", secrets.HashToken("unknown"), d.now},
	}
	for _, c := range refused {
		err := d.store.Bootstrap(ctx, c.hash, c.now, user, d.newSession(user.ID), d.event("user.bootstrap"))
		if !errors.Is(err, identity.ErrInvalidToken) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	err := d.store.Bootstrap(ctx, hash, expires.Add(-time.Microsecond), user, d.newSession(user.ID), d.event("user.bootstrap"))
	if err != nil {
		t.Fatalf("just before expiry: %v", err)
	}

	// A used token stays used, even once no user exists any more.
	d.exec(t, "DELETE FROM users")
	bob := d.newUser("bob@example.com")
	err = d.store.Bootstrap(ctx, hash, d.now, bob, d.newSession(bob.ID), d.event("user.bootstrap"))
	if !errors.Is(err, identity.ErrInvalidToken) {
		t.Errorf("second use: %v", err)
	}
}

func TestSQLBootstrapIsAllOrNothing(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	expires := d.now.Add(identity.BootstrapTokenLifetime)
	hash := d.bootstrapToken(t, "token", expires)
	user := d.newUser("ada@example.com")
	session := d.newSession(user.ID)
	event := d.event("user.bootstrap")

	unused := func(step string) {
		t.Helper()
		if d.count(t, "SELECT count(*) FROM users") != 0 || d.count(t, "SELECT count(*) FROM sessions") != 0 ||
			d.count(t, "SELECT count(*) FROM user_tokens WHERE token_hash = $1 AND used_at IS NULL", hash) != 1 ||
			d.audited(t, event) != 0 {
			t.Errorf("%s: the failed bootstrap left changes behind", step)
		}
	}
	// The database refuses the last audit event.
	err := d.store.Bootstrap(ctx, hash, d.now, user, session, event, d.rejected())
	if sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	unused("audit")

	invalid := user
	invalid.InstanceRole = "root"
	err = d.store.Bootstrap(ctx, hash, d.now, invalid, session, event)
	if sqlState(err) != "23514" {
		t.Fatalf("refused user: %v", err)
	}
	unused("user")

	// Without its audit event a new token does not replace the old one.
	next := secrets.HashToken("next")
	err = d.store.CreateBootstrapToken(ctx, uuid.Must(uuid.NewV7()), next, expires, d.rejected())
	if sqlState(err) != "23514" {
		t.Fatalf("token without audit: %v", err)
	}
	if d.count(t, "SELECT count(*) FROM user_tokens WHERE token_hash = $1", next) != 0 {
		t.Error("the token was stored without its audit event")
	}
	unused("token")

	if err := d.store.Bootstrap(ctx, hash, d.now, user, session, event); err != nil {
		t.Fatalf("the original token must still work: %v", err)
	}
}

func TestSQLBootstrapConcurrentlySucceedsOnce(t *testing.T) {
	d := newSQLIdentity(t)
	expires := d.now.Add(identity.BootstrapTokenLifetime)
	// Two live tokens show that even they cannot create two administrators.
	hashes := [][]byte{d.bootstrapToken(t, "first", expires), d.addToken(t, "bootstrap", "second", expires)}

	// The gate is the lock the store takes, see LockBootstrap.
	errs := race(t, d.pool, 4, "SELECT pg_advisory_xact_lock(hashtext('forgecloud.bootstrap')::bigint)",
		func(ctx context.Context, i int) error {
			user := d.newUser(fmt.Sprintf("admin%d@example.com", i))
			return d.store.Bootstrap(ctx, hashes[i%len(hashes)], d.now, user, d.newSession(user.ID), d.event("user.bootstrap"))
		})
	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, identity.ErrAlreadyBootstrapped):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d bootstraps succeeded, want 1", succeeded)
	}
	if users, sessions := d.count(t, "SELECT count(*) FROM users"), d.count(t, "SELECT count(*) FROM sessions"); users != 1 || sessions != 1 {
		t.Errorf("%d users and %d sessions", users, sessions)
	}
	if n := d.count(t, "SELECT count(*) FROM audit_events WHERE action = 'user.bootstrap'"); n != 1 {
		t.Errorf("%d audit events", n)
	}
}

func TestSQLUsersByEmail(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	if _, err := d.store.UserByEmail(ctx, "ada@example.com"); !errors.Is(err, identity.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
	user := d.admin(t)

	got, err := d.store.UserByEmail(ctx, "ada@example.COM")
	if err != nil {
		t.Fatal(err)
	}
	want := identity.Credentials{
		User:         identity.User{ID: user.ID, Email: "Ada@Example.com", DisplayName: "Ada", InstanceRole: authz.Admin},
		PasswordHash: "hash",
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	d.exec(t, "UPDATE users SET disabled_at = now() WHERE id = $1", user.ID)
	if err := d.store.UpdatePasswordHash(ctx, user.ID, "stronger"); err != nil {
		t.Fatal(err)
	}
	got, err = d.store.UserByEmail(ctx, "Ada@Example.com")
	if err != nil || !got.Disabled || got.PasswordHash != "stronger" {
		t.Errorf("after disabling and rehashing: %+v %v", got, err)
	}
	if d.count(t, "SELECT count(*) FROM users WHERE id = $1 AND updated_at > created_at", user.ID) != 1 {
		t.Error("updated_at did not move")
	}
}

func TestSQLSessions(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	user := d.admin(t)
	stored := func(id uuid.UUID) (ip, agent *string) {
		t.Helper()
		if err := d.pool.QueryRow(ctx, "SELECT host(ip), user_agent FROM sessions WHERE id = $1", id).Scan(&ip, &agent); err != nil {
			t.Fatal(err)
		}
		return ip, agent
	}

	// A link local address carries a zone, which is not stored.
	first := d.newSession(user.ID)
	first.IP, first.UserAgent = netip.MustParseAddr("fe80::1%eth0"), ""
	login := d.event("session.login")
	if err := d.store.CreateSession(ctx, first, nil, login); err != nil {
		t.Fatal(err)
	}
	got, err := d.store.SessionByTokenHash(ctx, first.TokenHash)
	if err != nil {
		t.Fatal(err)
	}
	wantUser := identity.User{ID: user.ID, Email: user.Email, DisplayName: user.DisplayName, InstanceRole: authz.Admin}
	if got.ID != first.ID || got.User != wantUser || !got.CreatedAt.Equal(first.CreatedAt) ||
		!got.LastSeenAt.Equal(first.CreatedAt) || !got.ExpiresAt.Equal(first.ExpiresAt) {
		t.Errorf("session %+v", got)
	}
	if ip, agent := stored(first.ID); ip == nil || *ip != "fe80::1" || agent != nil {
		t.Errorf("stored ip %v agent %v", ip, agent)
	}
	if d.audited(t, login) != 1 {
		t.Error("the login was not audited")
	}

	// A new login replaces the session the browser held.
	second := d.newSession(user.ID)
	if err := d.store.CreateSession(ctx, second, first.TokenHash, d.event("session.login")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.SessionByTokenHash(ctx, first.TokenHash); !errors.Is(err, identity.ErrNoSession) {
		t.Errorf("replaced session: %v", err)
	}
	if ip, agent := stored(second.ID); ip == nil || *ip != "203.0.113.7" || agent == nil || *agent != "test agent" {
		t.Errorf("stored ip %v agent %v", ip, agent)
	}

	// No address, and a previous token that no longer exists.
	third := d.newSession(user.ID)
	third.IP = netip.Addr{}
	if err := d.store.CreateSession(ctx, third, secrets.HashToken("gone"), d.event("session.login")); err != nil {
		t.Fatal(err)
	}
	if ip, _ := stored(third.ID); ip != nil {
		t.Errorf("stored ip %q for an unknown address", *ip)
	}

	// Without its audit event nothing changes.
	fourth := d.newSession(user.ID)
	err = d.store.CreateSession(ctx, fourth, second.TokenHash, d.rejected())
	if sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	if _, err := d.store.SessionByTokenHash(ctx, second.TokenHash); err != nil {
		t.Errorf("the previous session was removed: %v", err)
	}
	if _, err := d.store.SessionByTokenHash(ctx, fourth.TokenHash); !errors.Is(err, identity.ErrNoSession) {
		t.Errorf("a session without audit: %v", err)
	}

	// A session needs an existing user.
	orphan := d.newSession(uuid.Must(uuid.NewV7()))
	event := d.event("session.login")
	if err := d.store.CreateSession(ctx, orphan, nil, event); sqlState(err) != "23503" || d.audited(t, event) != 0 {
		t.Errorf("session without user: %v", err)
	}

	d.exec(t, "UPDATE users SET disabled_at = now() WHERE id = $1", user.ID)
	if got, err := d.store.SessionByTokenHash(ctx, second.TokenHash); err != nil || !got.User.Disabled {
		t.Errorf("disabled user: %+v %v", got.User, err)
	}
}

func TestSQLTouchAndEndSession(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	user := d.admin(t)
	session := d.newSession(user.ID)
	if err := d.store.CreateSession(ctx, session, nil, d.event("session.login")); err != nil {
		t.Fatal(err)
	}
	lastSeen := func() time.Time {
		t.Helper()
		got, err := d.store.SessionByTokenHash(ctx, session.TokenHash)
		if err != nil {
			t.Fatal(err)
		}
		return got.LastSeenAt
	}

	later := d.now.Add(5 * time.Minute)
	if err := d.store.TouchSession(ctx, session.ID, later); err != nil {
		t.Fatal(err)
	}
	if got := lastSeen(); !got.Equal(later) {
		t.Errorf("last seen %v, want %v", got, later)
	}
	// An older request that finishes late does not move it back.
	if err := d.store.TouchSession(ctx, session.ID, d.now); err != nil {
		t.Fatal(err)
	}
	if got := lastSeen(); !got.Equal(later) {
		t.Errorf("last seen moved back to %v", got)
	}
	if err := d.store.TouchSession(ctx, uuid.Must(uuid.NewV7()), later); err != nil {
		t.Errorf("unknown session: %v", err)
	}

	if err := d.store.DeleteSession(ctx, session.ID, d.rejected()); sqlState(err) != "23514" {
		t.Fatalf("refused event: %v", err)
	}
	lastSeen()
	logout := d.event("session.logout")
	if err := d.store.DeleteSession(ctx, session.ID, logout); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.SessionByTokenHash(ctx, session.TokenHash); !errors.Is(err, identity.ErrNoSession) {
		t.Errorf("ended session: %v", err)
	}
	if d.audited(t, logout) != 1 {
		t.Error("the logout was not audited")
	}
	if err := d.store.DeleteSession(ctx, session.ID, d.event("session.logout")); err != nil {
		t.Errorf("ending an ended session: %v", err)
	}
}

func TestSQLPurgeRemovesExpiredData(t *testing.T) {
	d := newSQLIdentity(t)
	ctx := t.Context()
	user := d.admin(t)
	day := 24 * time.Hour
	expiredBefore, idleBefore, keysBefore := d.now.Add(-7*day), d.now.Add(-14*day), d.now.Add(-day)

	sessions := []struct {
		name                   string
		created, expires, seen time.Duration // relative to now
		gone                   bool
	}{
		{name: "fresh", created: -day, expires: 29 * day, seen: -time.Hour},
		{name: "expired", created: -40 * day, expires: -10 * day, seen: -time.Hour, gone: true},
		{name: "expired recently", created: -31 * day, expires: -day, seen: -time.Hour},
		{name: "idle", created: -20 * day, expires: 10 * day, seen: -20 * day, gone: true},
		{name: "idle recently", created: -10 * day, expires: 20 * day, seen: -10 * day},
	}
	hashes := map[string][]byte{}
	for _, c := range sessions {
		s := d.newSession(user.ID)
		s.CreatedAt, s.ExpiresAt = d.now.Add(c.created), d.now.Add(c.expires)
		if err := d.store.CreateSession(ctx, s, nil, d.event("session.login")); err != nil {
			t.Fatal(err)
		}
		if err := d.store.TouchSession(ctx, s.ID, d.now.Add(c.seen)); err != nil {
			t.Fatal(err)
		}
		hashes[c.name] = s.TokenHash
	}
	oldToken := d.addToken(t, "password_reset", "old", d.now.Add(-10*day))
	recentToken := d.addToken(t, "password_reset", "recent", d.now.Add(-day))
	liveToken := d.addToken(t, "invitation", "live", d.now.Add(day))
	for key, age := range map[string]time.Duration{"old": 25 * time.Hour, "new": 23 * time.Hour} {
		d.exec(t, `INSERT INTO idempotency_keys (user_id, key, request_hash, response_status, response_body, created_at)
			VALUES ($1, $2, $3, 201, '{}', $4)`, user.ID, key, []byte{1}, d.now.Add(-age))
	}

	if err := d.store.Purge(ctx, expiredBefore, idleBefore, keysBefore); err != nil {
		t.Fatal(err)
	}
	for _, c := range sessions {
		_, err := d.store.SessionByTokenHash(ctx, hashes[c.name])
		if gone := errors.Is(err, identity.ErrNoSession); gone != c.gone || (!gone && err != nil) {
			t.Errorf("%s session: removed %v, want %v (%v)", c.name, gone, c.gone, err)
		}
	}
	tokens := func(hash []byte) int {
		t.Helper()
		return d.count(t, "SELECT count(*) FROM user_tokens WHERE token_hash = $1", hash)
	}
	if tokens(oldToken) != 0 || tokens(recentToken) != 1 || tokens(liveToken) != 1 {
		t.Errorf("tokens old %d recent %d live %d", tokens(oldToken), tokens(recentToken), tokens(liveToken))
	}
	if d.count(t, "SELECT count(*) FROM idempotency_keys WHERE key = 'old'") != 0 ||
		d.count(t, "SELECT count(*) FROM idempotency_keys WHERE key = 'new'") != 1 {
		t.Error("the wrong idempotency keys were removed")
	}
}
