package identity_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

var cheap = identity.Params{Memory: 64, Time: 1, Threads: 1}

const goodPassword = "a long passphrase"

type fixture struct {
	svc    *identity.Service
	store  *servertest.Identity
	log    *servertest.AuditLog
	clock  *servertest.Clock
	hasher *identity.Hasher
}

func setup(t *testing.T) fixture {
	t.Helper()
	log := &servertest.AuditLog{}
	store := servertest.NewIdentity(log)
	clock := servertest.NewClock()
	hasher := identity.NewHasher(cheap, 4)
	recorder := audit.NewRecorder(log, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc, err := identity.NewService(t.Context(), store, hasher, recorder, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{svc: svc, store: store, log: log, clock: clock, hasher: hasher}
}

func (f fixture) bootstrapToken(t *testing.T) secret.String {
	t.Helper()
	token, expires, err := f.svc.CreateBootstrapToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token.Expose(), "fcb_") || !expires.Equal(f.clock.Now().Add(30*time.Minute)) {
		t.Fatalf("token form or expiry wrong, expires %v", expires)
	}
	return token
}

func (f fixture) admin(t *testing.T) identity.SignedIn {
	t.Helper()
	signedIn, err := f.svc.Bootstrap(t.Context(), identity.BootstrapInput{
		Token: f.bootstrapToken(t), Email: "admin@example.com", DisplayName: "Admin", Password: secret.New(goodPassword),
	})
	if err != nil {
		t.Fatal(err)
	}
	return signedIn
}

func (f fixture) login(t *testing.T, email, password string) (identity.SignedIn, error) {
	t.Helper()
	return f.svc.Login(t.Context(), identity.LoginInput{Email: email, Password: secret.New(password)})
}

func wantCode(t *testing.T, err error, code apperr.Code) {
	t.Helper()
	if !apperr.Is(err, code) {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestBootstrap(t *testing.T) {
	f := setup(t)
	signedIn := f.admin(t)
	if signedIn.User.InstanceRole != authz.Admin || signedIn.Token.IsZero() {
		t.Fatalf("unexpected result %+v", signedIn.User)
	}
	session, err := f.svc.Authenticate(t.Context(), signedIn.Token)
	if err != nil || session.User.Email != "admin@example.com" {
		t.Fatalf("session: %+v %v", session, err)
	}
	if len(f.log.Find("user.bootstrap")) != 1 || len(f.log.Find("bootstrap_token.create")) != 1 {
		t.Fatalf("audit events %v", f.log.Events())
	}
	_, _, err = f.svc.CreateBootstrapToken(t.Context())
	wantCode(t, err, apperr.AlreadyExists)
	_, err = f.svc.Bootstrap(t.Context(), identity.BootstrapInput{Token: secret.New("fcb_x"), Email: "b@example.com", DisplayName: "B", Password: secret.New(goodPassword)})
	wantCode(t, err, apperr.AlreadyExists)
}

func TestBootstrapTokenRules(t *testing.T) {
	f := setup(t)
	old := f.bootstrapToken(t)
	current := f.bootstrapToken(t)
	in := identity.BootstrapInput{Email: "a@example.com", DisplayName: "A", Password: secret.New(goodPassword)}

	for name, token := range map[string]secret.String{
		"replaced":  old,
		"unknown":   secret.New("fcb_" + strings.Repeat("A", 43)),
		"malformed": secret.New("hello"),
		"empty":     {},
	} {
		in.Token = token
		if _, err := f.svc.Bootstrap(t.Context(), in); !apperr.Is(err, apperr.InvalidCredentials) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.clock.Advance(31 * time.Minute)
	in.Token = current
	_, err := f.svc.Bootstrap(t.Context(), in)
	wantCode(t, err, apperr.InvalidCredentials)
	if n, _ := f.store.CountUsers(t.Context()); n != 0 {
		t.Fatalf("%d users created", n)
	}
}

func TestBootstrapConcurrentlySucceedsOnce(t *testing.T) {
	f := setup(t)
	token := f.bootstrapToken(t)
	var wg sync.WaitGroup
	var succeeded atomic.Int32
	for range 8 {
		wg.Go(func() {
			_, err := f.svc.Bootstrap(context.Background(), identity.BootstrapInput{Token: token, Email: "a@example.com", DisplayName: "A", Password: secret.New(goodPassword)})
			if err == nil {
				succeeded.Add(1)
			} else if !apperr.Is(err, apperr.AlreadyExists) && !apperr.Is(err, apperr.InvalidCredentials) {
				t.Errorf("unexpected error %v", err)
			}
		})
	}
	wg.Wait()
	if succeeded.Load() != 1 {
		t.Fatalf("%d bootstraps succeeded", succeeded.Load())
	}
}

func TestBootstrapValidation(t *testing.T) {
	f := setup(t)
	token := f.bootstrapToken(t)
	cases := map[string]struct {
		email, name, password, field, code string
	}{
		"bad email":       {"nope", "A", goodPassword, "email", "invalid_email"},
		"display form":    {"A <a@example.com>", "A", goodPassword, "email", "invalid_email"},
		"blank name":      {"a@example.com", "   ", goodPassword, "display_name", "invalid_name"},
		"control in name": {"a@example.com", "a\x00b", goodPassword, "display_name", "invalid_name"},
		"short password":  {"a@example.com", "A", "elevenchars", "password", "too_short"},
		"long password":   {"a@example.com", "A", strings.Repeat("é", 129), "password", "too_long"},
		"common password": {"a@example.com", "A", "PassWord1234", "password", "too_common"},
	}
	for name, c := range cases {
		_, err := f.svc.Bootstrap(t.Context(), identity.BootstrapInput{Token: token, Email: c.email, DisplayName: c.name, Password: secret.New(c.password)})
		var e *apperr.Error
		if !errors.As(err, &e) || e.Code != apperr.ValidationFailed || len(e.Fields) != 1 || e.Fields[0].Field != c.field || e.Fields[0].Code != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	// 128 characters of two bytes each are allowed.
	if _, err := f.svc.Bootstrap(t.Context(), identity.BootstrapInput{Token: token, Email: "a@example.com", DisplayName: "A", Password: secret.New(strings.Repeat("é", 128))}); err != nil {
		t.Fatalf("maximum length refused: %v", err)
	}
}

func TestLogin(t *testing.T) {
	f := setup(t)
	first := f.admin(t)

	again, err := f.svc.Login(t.Context(), identity.LoginInput{
		Email: "ADMIN@example.com", Password: secret.New(goodPassword), Previous: first.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.Token.Expose() == first.Token.Expose() {
		t.Fatal("the session token was reused")
	}
	if _, err := f.svc.Authenticate(t.Context(), first.Token); !apperr.Is(err, apperr.Unauthenticated) {
		t.Fatalf("previous session still works: %v", err)
	}
	if f.store.SessionCount() != 1 {
		t.Fatalf("%d sessions", f.store.SessionCount())
	}
}

func TestLoginFailuresLookAlike(t *testing.T) {
	f := setup(t)
	f.admin(t)
	hash, err := f.hasher.Hash(t.Context(), secret.New(goodPassword))
	if err != nil {
		t.Fatal(err)
	}
	disabled := servertest.Credentials("off@example.com", "Off", authz.Member, hash)
	disabled.Disabled = true
	f.store.AddUser(disabled)

	var messages []string
	for _, c := range []struct{ email, password string }{
		{"admin@example.com", "wrong password here"},
		{"nobody@example.com", goodPassword},
		{"off@example.com", goodPassword},
		{"not an email, maybe a typed password", "x"},
	} {
		_, err := f.login(t, c.email, c.password)
		wantCode(t, err, apperr.InvalidCredentials)
		messages = append(messages, err.Error())
	}
	for _, m := range messages {
		if m != messages[0] {
			t.Fatalf("errors differ: %q and %q", m, messages[0])
		}
	}
	failures := f.log.Find("session.login")[1:] // the first is the bootstrap sign in
	var reasons []string
	for _, e := range failures {
		if e.Outcome != audit.Failure {
			t.Fatalf("outcome %s", e.Outcome)
		}
		reasons = append(reasons, e.Details["reason"].(string))
	}
	if got := strings.Join(reasons, ","); got != "wrong_password,unknown_user,disabled,unknown_user" {
		t.Fatalf("reasons %s", got)
	}
	if _, ok := failures[3].Details["email"]; ok {
		t.Fatal("a malformed email was written to the audit log")
	}
}

func TestSessionExpiry(t *testing.T) {
	f := setup(t)
	signedIn := f.admin(t)

	// Used within the idle window, the session lasts until the absolute limit.
	for range 4 {
		f.clock.Advance(6 * 24 * time.Hour)
		if _, err := f.svc.Authenticate(t.Context(), signedIn.Token); err != nil {
			t.Fatalf("after use: %v", err)
		}
	}
	f.clock.Advance(6 * 24 * time.Hour)
	_, err := f.svc.Authenticate(t.Context(), signedIn.Token)
	wantCode(t, err, apperr.Unauthenticated)

	idle, err := f.login(t, "admin@example.com", goodPassword)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(7 * 24 * time.Hour)
	_, err = f.svc.Authenticate(t.Context(), idle.Token)
	wantCode(t, err, apperr.Unauthenticated)

	if err := f.svc.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledUserLosesSession(t *testing.T) {
	f := setup(t)
	signedIn := f.admin(t)
	f.store.SetDisabled(signedIn.User.ID, true)
	_, err := f.svc.Authenticate(t.Context(), signedIn.Token)
	wantCode(t, err, apperr.Unauthenticated)
}

func TestLogout(t *testing.T) {
	f := setup(t)
	signedIn := f.admin(t)
	session, err := f.svc.Authenticate(t.Context(), signedIn.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Logout(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Authenticate(t.Context(), signedIn.Token)
	wantCode(t, err, apperr.Unauthenticated)
	if len(f.log.Find("session.logout")) != 1 {
		t.Fatal("logout not audited")
	}
}

func TestAuditFailureFailsTheOperation(t *testing.T) {
	f := setup(t)
	f.admin(t)
	f.log.Fail(errors.New("disk full"))
	before := f.store.SessionCount()
	if _, err := f.login(t, "admin@example.com", goodPassword); err == nil {
		t.Fatal("login succeeded without an audit record")
	}
	if f.store.SessionCount() != before {
		t.Fatal("a session was created without an audit record")
	}
	if _, err := f.login(t, "admin@example.com", "wrong password here"); apperr.Is(err, apperr.InvalidCredentials) || err == nil {
		t.Fatalf("failed login without an audit record: %v", err)
	}
}

func TestLoginRaisesHashParameters(t *testing.T) {
	f := setup(t)
	old, err := identity.NewHasher(identity.Params{Memory: 32, Time: 1, Threads: 1}, 1).Hash(t.Context(), secret.New(goodPassword))
	if err != nil {
		t.Fatal(err)
	}
	user := servertest.Credentials("m@example.com", "M", authz.Member, old)
	f.store.AddUser(user)
	if _, err := f.login(t, "m@example.com", goodPassword); err != nil {
		t.Fatal(err)
	}
	if got := f.store.User(user.ID).PasswordHash; !strings.Contains(got, "m=64,") {
		t.Fatalf("hash not upgraded: %s", got)
	}
}

func TestHasher(t *testing.T) {
	h := identity.NewHasher(cheap, 1)
	hash, err := h.Hash(t.Context(), secret.New(goodPassword))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Fatalf("unexpected format %s", hash)
	}
	ok, outdated, err := h.Verify(t.Context(), secret.New(goodPassword), hash)
	if !ok || outdated || err != nil {
		t.Fatalf("verify: %v %v %v", ok, outdated, err)
	}
	if ok, _, _ := h.Verify(t.Context(), secret.New(goodPassword+"x"), hash); ok {
		t.Fatal("wrong password accepted")
	}
	for _, bad := range []string{"", "plain", "$argon2i$v=19$m=64,t=1,p=1$c2FsdA$aGFzaGhhc2hoYXNoaGFzaA", "$argon2id$v=19$m=99999999,t=1,p=1$c2FsdA$aGFzaGhhc2hoYXNoaGFzaA"} {
		if _, _, err := h.Verify(t.Context(), secret.New(goodPassword), bad); err == nil {
			t.Errorf("accepted hash %q", bad)
		}
	}
}

func TestDefaultParamsAreOWASPMinimum(t *testing.T) {
	if identity.DefaultParams != (identity.Params{Memory: 19456, Time: 2, Threads: 1}) {
		t.Fatalf("parameters changed: %+v", identity.DefaultParams)
	}
}
