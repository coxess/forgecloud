package servers_test

import (
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/servertest"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

type fixture struct {
	svc         *servers.Service
	store       *servertest.Servers
	metrics     *servertest.Metrics
	log         *servertest.AuditLog
	clock       *servertest.Clock
	connections *servertest.Connections
	authority   *ca.Authority
	admin       authz.Principal
	member      authz.Principal
}

func setup(t *testing.T) *fixture {
	t.Helper()
	ring, err := secrets.ParseKeyring(secret.New(base64.StdEncoding.EncodeToString(make([]byte, 32))))
	if err != nil {
		t.Fatal(err)
	}
	clock := servertest.NewClock()
	authority, err := ca.Create(t.TempDir(), secrets.NewBox(ring), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		log:         &servertest.AuditLog{},
		metrics:     servertest.NewMetrics(),
		clock:       clock,
		connections: &servertest.Connections{},
		authority:   authority,
		admin:       authz.Principal{UserID: uuid.New(), InstanceRole: authz.Admin},
		member:      authz.Principal{UserID: uuid.New(), InstanceRole: authz.Member},
	}
	f.store = servertest.NewServers(f.log)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	public, _ := url.Parse("https://forge.example.com")
	f.svc = servers.NewService(f.store, authority, telemetry.NewService(f.metrics, clock.Now),
		audit.NewRecorder(f.log, logger), f.connections, logger, clock.Now,
		servers.Config{PublicURL: public, AgentPort: "7443", Version: "0.2.0"})
	return f
}

func ptr(s string) *string { return &s }

func (f *fixture) register(t *testing.T, name string) (servers.View, servers.Install) {
	t.Helper()
	view, install, err := f.svc.Create(t.Context(), f.admin, servers.NewServer{Name: name, PublicIPv4: ptr("203.0.113.10")})
	if err != nil {
		t.Fatal(err)
	}
	return view, install
}

func csr(t *testing.T) []byte {
	t.Helper()
	key, err := pki.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	der, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

var agent = servers.AgentInfo{Version: "0.2.0", Host: servers.HostInfo{Hostname: "fra-1", OS: "ubuntu", Arch: "arm64", CPUCount: 4, ProtocolMajor: 1}}

func (f *fixture) enroll(t *testing.T, token secret.String) servers.Credential {
	t.Helper()
	credential, err := f.svc.Enroll(t.Context(), token, csr(t), agent)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func wantCode(t *testing.T, err error, code apperr.Code) {
	t.Helper()
	if !apperr.Is(err, code) {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestRegisterReturnsInstallCommand(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "  fra-1  ")
	if view.Name != "fra-1" || view.Status != servers.Pending || view.Metrics != nil || view.AgentOutdated || !view.RoutesInSync {
		t.Fatalf("view %+v", view)
	}
	token := install.Token.Expose()
	if !strings.HasPrefix(token, "fce_") || len(token) != 47 {
		t.Fatalf("token form, length %d", len(token))
	}
	if !install.ExpiresAt.Equal(f.clock.Now().Add(30 * time.Minute)) {
		t.Fatalf("expires %v", install.ExpiresAt)
	}
	want := "curl -fsSL https://forge.example.com/install/agent.sh -o agent.sh && sudo sh agent.sh --server forge.example.com:7443 --ca-pin " + f.authority.Pin()
	if install.Command != want {
		t.Fatalf("command %q", install.Command)
	}
	if strings.Contains(install.Command, token) {
		t.Fatal("the command contains the token")
	}
	for _, e := range f.log.Events() {
		for _, v := range e.Details {
			if s, ok := v.(string); ok && strings.Contains(s, token) {
				t.Fatal("the token is in an audit record")
			}
		}
	}
	if len(f.log.Find("server.register")) != 1 {
		t.Fatal("registration not audited")
	}
}

func TestRegisterValidation(t *testing.T) {
	f := setup(t)
	f.register(t, "fra-1")
	cases := map[string]struct {
		in    servers.NewServer
		code  apperr.Code
		field string
	}{
		"duplicate name":    {servers.NewServer{Name: "FRA-1", PublicIPv4: ptr("203.0.113.11")}, apperr.AlreadyExists, ""},
		"no address":        {servers.NewServer{Name: "a"}, apperr.ValidationFailed, "public_ipv4"},
		"empty addresses":   {servers.NewServer{Name: "a", PublicIPv4: ptr(""), PublicIPv6: ptr("")}, apperr.ValidationFailed, "public_ipv4"},
		"v6 as v4":          {servers.NewServer{Name: "a", PublicIPv4: ptr("2001:db8::1")}, apperr.ValidationFailed, "public_ipv4"},
		"v4 as v6":          {servers.NewServer{Name: "a", PublicIPv6: ptr("203.0.113.1")}, apperr.ValidationFailed, "public_ipv6"},
		"mapped v4":         {servers.NewServer{Name: "a", PublicIPv6: ptr("::ffff:203.0.113.1")}, apperr.ValidationFailed, "public_ipv6"},
		"zone":              {servers.NewServer{Name: "a", PublicIPv6: ptr("fe80::1%eth0")}, apperr.ValidationFailed, "public_ipv6"},
		"unspecified":       {servers.NewServer{Name: "a", PublicIPv4: ptr("0.0.0.0")}, apperr.ValidationFailed, "public_ipv4"},
		"multicast":         {servers.NewServer{Name: "a", PublicIPv4: ptr("224.0.0.1")}, apperr.ValidationFailed, "public_ipv4"},
		"hostname":          {servers.NewServer{Name: "a", PublicIPv4: ptr("example.com")}, apperr.ValidationFailed, "public_ipv4"},
		"blank name":        {servers.NewServer{Name: " ", PublicIPv4: ptr("203.0.113.1")}, apperr.ValidationFailed, "name"},
		"long name":         {servers.NewServer{Name: strings.Repeat("a", 64), PublicIPv4: ptr("203.0.113.1")}, apperr.ValidationFailed, "name"},
		"control character": {servers.NewServer{Name: "a\nb", PublicIPv4: ptr("203.0.113.1")}, apperr.ValidationFailed, "name"},
	}
	for name, c := range cases {
		_, _, err := f.svc.Create(t.Context(), f.admin, c.in)
		var e *apperr.Error
		if !errors.As(err, &e) || e.Code != c.code || (c.field != "" && e.Fields[0].Field != c.field) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUpdate(t *testing.T) {
	f := setup(t)
	view, _ := f.register(t, "fra-1")
	updated, err := f.svc.Update(t.Context(), f.admin, view.ID, servers.Patch{PublicIPv6: servers.Optional{Set: true, Value: ptr("2001:db8::1")}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "fra-1" || updated.PublicIPv4.String() != "203.0.113.10" || updated.PublicIPv6.String() != "2001:db8::1" {
		t.Fatalf("%+v", updated.Server)
	}
	updated, err = f.svc.Update(t.Context(), f.admin, view.ID, servers.Patch{Name: ptr("ams-1"), PublicIPv4: servers.Optional{Set: true}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "ams-1" || updated.PublicIPv4.IsValid() {
		t.Fatalf("%+v", updated.Server)
	}
	_, err = f.svc.Update(t.Context(), f.admin, view.ID, servers.Patch{PublicIPv6: servers.Optional{Set: true}})
	wantCode(t, err, apperr.ValidationFailed)
	if current, _ := f.store.Snapshot(view.ID); !current.PublicIPv6.IsValid() {
		t.Fatal("a refused patch changed the server")
	}
	_, err = f.svc.Update(t.Context(), f.admin, uuid.New(), servers.Patch{Name: ptr("x")})
	wantCode(t, err, apperr.NotFound)
}

func TestMemberAccess(t *testing.T) {
	f := setup(t)
	granted, _ := f.register(t, "granted")
	other, _ := f.register(t, "other")
	f.store.Grant(granted.ID, f.member.UserID)
	ctx := t.Context()

	list, more, err := f.svc.List(ctx, f.member, 50, uuid.Nil)
	if err != nil || more || len(list) != 1 || list[0].ID != granted.ID {
		t.Fatalf("member list: %v %v", list, err)
	}
	if _, err := f.svc.Get(ctx, f.member, granted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Metrics(ctx, f.member, granted.ID, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	counts, err := f.svc.Overview(ctx, f.member)
	if err != nil || counts.Total != 1 || counts.Pending != 1 {
		t.Fatalf("member overview %+v %v", counts, err)
	}
	counts, err = f.svc.Overview(ctx, f.admin)
	if err != nil || counts.Total != 2 {
		t.Fatalf("admin overview %+v %v", counts, err)
	}

	_, err = f.svc.Get(ctx, f.member, other.ID)
	wantCode(t, err, apperr.NotFound)
	_, err = f.svc.Metrics(ctx, f.member, other.ID, nil, nil, 0)
	wantCode(t, err, apperr.NotFound)
	_, _, err = f.svc.Create(ctx, f.member, servers.NewServer{Name: "x", PublicIPv4: ptr("203.0.113.1")})
	wantCode(t, err, apperr.Forbidden)
	for name, call := range map[string]func(uuid.UUID) error{
		"update": func(id uuid.UUID) error {
			_, err := f.svc.Update(ctx, f.member, id, servers.Patch{Name: ptr("y")})
			return err
		},
		"delete": func(id uuid.UUID) error { return f.svc.Delete(ctx, f.member, id) },
		"enrolment": func(id uuid.UUID) error {
			_, err := f.svc.CreateEnrollment(ctx, f.member, id)
			return err
		},
		"revoke": func(id uuid.UUID) error { _, err := f.svc.Revoke(ctx, f.member, id); return err },
	} {
		if err := call(granted.ID); !apperr.Is(err, apperr.Forbidden) {
			t.Errorf("%s granted: %v", name, err)
		}
		if err := call(other.ID); !apperr.Is(err, apperr.NotFound) {
			t.Errorf("%s other: %v", name, err)
		}
	}
	denied := 0
	for _, e := range f.log.Events() {
		if e.Outcome == audit.Denied && e.ActorID.UUID == f.member.UserID {
			denied++
		}
	}
	if denied != 11 {
		t.Errorf("%d denied events, want 11", denied)
	}
	if current, _ := f.store.Snapshot(granted.ID); current.Name != "granted" {
		t.Fatal("a member changed a server")
	}
}

func TestPagination(t *testing.T) {
	f := setup(t)
	for _, name := range []string{"a", "b", "c"} {
		f.register(t, name)
	}
	first, more, err := f.svc.List(t.Context(), f.admin, 2, uuid.Nil)
	if err != nil || !more || len(first) != 2 || first[0].Name != "c" {
		t.Fatalf("first page %v %v %v", first, more, err)
	}
	rest, more, err := f.svc.List(t.Context(), f.admin, 2, first[1].ID)
	if err != nil || more || len(rest) != 1 || rest[0].Name != "a" {
		t.Fatalf("second page %v %v %v", rest, more, err)
	}
}

func TestEnrollment(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	credential := f.enroll(t, install.Token)
	if credential.ServerID != view.ID || len(credential.CABundleDER) != 1 {
		t.Fatalf("%+v", credential)
	}
	if err := f.svc.Authenticate(t.Context(), view.ID, credential.Certificate.Serial); err != nil {
		t.Fatal(err)
	}
	got, _ := f.store.Snapshot(view.ID)
	if got.Status != servers.Pending || got.AgentVersion != "0.2.0" || f.store.HostInfo(view.ID).CPUCount != 4 {
		t.Fatalf("%+v", got)
	}
	_, err := f.svc.Enroll(t.Context(), install.Token, csr(t), agent)
	wantCode(t, err, apperr.EnrollmentRefused)

	events := f.log.Find("server.enroll")
	if len(events) != 2 || events[0].Outcome != audit.Success || events[0].ActorType != audit.ActorAgent || events[1].Outcome != audit.Failure {
		t.Fatalf("audit %+v", events)
	}
}

func TestEnrollmentTokenRules(t *testing.T) {
	f := setup(t)
	view, first := f.register(t, "fra-1")
	second, err := f.svc.CreateEnrollment(t.Context(), f.admin, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]secret.String{
		"replaced":  first.Token,
		"unknown":   secret.New("fce_" + strings.Repeat("A", 43)),
		"bootstrap": secret.New("fcb_" + strings.Repeat("A", 43)),
		"empty":     {},
	} {
		if _, err := f.svc.Enroll(t.Context(), token, csr(t), agent); !apperr.Is(err, apperr.EnrollmentRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A bad request does not use up the token.
	_, err = f.svc.Enroll(t.Context(), second.Token, []byte("garbage"), agent)
	wantCode(t, err, apperr.ValidationFailed)

	f.clock.Advance(30 * time.Minute)
	_, err = f.svc.Enroll(t.Context(), second.Token, csr(t), agent)
	wantCode(t, err, apperr.EnrollmentRefused)

	third, err := f.svc.CreateEnrollment(t.Context(), f.admin, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.enroll(t, third.Token)
}

func TestEnrollmentConcurrentUseSucceedsOnce(t *testing.T) {
	f := setup(t)
	_, install := f.register(t, "fra-1")
	requests := make([][]byte, 8)
	for i := range requests {
		requests[i] = csr(t)
	}
	var wg sync.WaitGroup
	var succeeded atomic.Int32
	for _, request := range requests {
		wg.Go(func() {
			_, err := f.svc.Enroll(t.Context(), install.Token, request, agent)
			switch {
			case err == nil:
				succeeded.Add(1)
			case !apperr.Is(err, apperr.EnrollmentRefused):
				t.Errorf("unexpected error %v", err)
			}
		})
	}
	wg.Wait()
	if succeeded.Load() != 1 {
		t.Fatalf("%d enrolments succeeded", succeeded.Load())
	}
}

func TestRevocationAndReenrollment(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	credential := f.enroll(t, install.Token)
	ctx := t.Context()
	pendingToken, err := f.svc.CreateEnrollment(ctx, f.admin, view.ID)
	if err != nil {
		t.Fatal(err)
	}

	revoked, err := f.svc.Revoke(ctx, f.admin, view.ID)
	if err != nil || revoked.Status != servers.Revoked {
		t.Fatalf("%+v %v", revoked.Server, err)
	}
	wantCode(t, f.svc.Authenticate(ctx, view.ID, credential.Certificate.Serial), apperr.ServerRevoked)
	wantCode(t, f.svc.Heartbeat(ctx, view.ID, telemetry.Sample{}), apperr.ServerRevoked)
	wantCode(t, f.svc.Connected(ctx, view.ID, agent, 0), apperr.ServerRevoked)
	_, err = f.svc.Renew(ctx, view.ID, csr(t))
	wantCode(t, err, apperr.ServerRevoked)
	_, err = f.svc.Enroll(ctx, pendingToken.Token, csr(t), agent)
	wantCode(t, err, apperr.EnrollmentRefused)
	if reasons := f.connections.Closed(view.ID); len(reasons) == 0 || !errors.Is(reasons[len(reasons)-1], servers.ErrRevoked) {
		t.Fatalf("stream not closed: %v", reasons)
	}

	again, err := f.svc.CreateEnrollment(ctx, f.admin, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh := f.enroll(t, again.Token)
	if err := f.svc.Authenticate(ctx, view.ID, fresh.Certificate.Serial); err != nil {
		t.Fatal(err)
	}
	wantCode(t, f.svc.Authenticate(ctx, view.ID, credential.Certificate.Serial), apperr.ServerRevoked)
}

func TestAuthenticateRejectsForeignAndUnknownSerials(t *testing.T) {
	f := setup(t)
	a, installA := f.register(t, "a")
	b, installB := f.register(t, "b")
	credentialA := f.enroll(t, installA.Token)
	f.enroll(t, installB.Token)
	wantCode(t, f.svc.Authenticate(t.Context(), b.ID, credentialA.Certificate.Serial), apperr.ServerRevoked)
	wantCode(t, f.svc.Authenticate(t.Context(), a.ID, "abc123"), apperr.ServerRevoked)
	f.store.Fail(errors.New("database down"))
	if err := f.svc.Authenticate(t.Context(), a.ID, credentialA.Certificate.Serial); err == nil || apperr.Is(err, apperr.ServerRevoked) {
		t.Fatalf("a database failure must not look like revocation: %v", err)
	}
}

func TestRenewKeepsThePreviousCertificate(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	old := f.enroll(t, install.Token)
	f.clock.Advance(21 * 24 * time.Hour)
	renewed, err := f.svc.Renew(t.Context(), view.ID, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Certificate.Serial == old.Certificate.Serial || !renewed.Certificate.NotAfter.After(old.Certificate.NotAfter) {
		t.Fatalf("%+v", renewed.Certificate)
	}
	for _, serial := range []string{old.Certificate.Serial, renewed.Certificate.Serial} {
		if err := f.svc.Authenticate(t.Context(), view.ID, serial); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.log.Find("server.certificate.renew")) != 1 {
		t.Fatal("renewal not audited")
	}
}

func TestHeartbeatOfflineDetectionAndMetrics(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	f.enroll(t, install.Token)
	ctx := t.Context()
	if err := f.svc.Connected(ctx, view.ID, agent, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Heartbeat(ctx, view.ID, telemetry.Sample{CPUPercent: 12.5, MemoryTotalBytes: 100}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Get(ctx, f.admin, view.ID)
	if err != nil || got.Status != servers.Online || got.Metrics == nil || got.Metrics.CPUPercent != 12.5 || !got.Metrics.SampledAt.Equal(f.clock.Now()) {
		t.Fatalf("%+v %v", got, err)
	}

	f.clock.Advance(servers.SilenceTimeout)
	if err := f.svc.SweepSilent(ctx); err != nil {
		t.Fatal(err)
	}
	if current, _ := f.store.Snapshot(view.ID); current.Status != servers.Online {
		t.Fatal("marked offline at exactly 45 seconds")
	}
	f.clock.Advance(time.Second)
	if err := f.svc.SweepSilent(ctx); err != nil {
		t.Fatal(err)
	}
	if current, _ := f.store.Snapshot(view.ID); current.Status != servers.Offline {
		t.Fatalf("status %s after 46 seconds", current.Status)
	}
	if reasons := f.connections.Closed(view.ID); len(reasons) != 2 || !errors.Is(reasons[1], servers.ErrSilent) {
		t.Fatalf("reasons %v", reasons)
	}

	samples, err := f.svc.Metrics(ctx, f.admin, view.ID, nil, nil, 0)
	if err != nil || len(samples) != 1 {
		t.Fatalf("samples %v %v", samples, err)
	}
	from, to := f.clock.Now(), f.clock.Now().Add(-time.Hour)
	_, err = f.svc.Metrics(ctx, f.admin, view.ID, &from, &to, 0)
	wantCode(t, err, apperr.ValidationFailed)
	long := f.clock.Now().Add(-30 * 24 * time.Hour)
	_, err = f.svc.Metrics(ctx, f.admin, view.ID, &long, nil, time.Minute)
	wantCode(t, err, apperr.ValidationFailed)
	if _, err := f.svc.Metrics(ctx, f.admin, view.ID, &long, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
}

func TestAgentOutdated(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	f.enroll(t, install.Token)
	for version, want := range map[string]bool{"0.2.0": false, "0.1.9": true, "v0.3.0": false, "0.2.0-rc1": true, "abc1234": true} {
		if err := f.svc.Connected(t.Context(), view.ID, servers.AgentInfo{Version: version}, 0); err != nil {
			t.Fatal(err)
		}
		got, err := f.svc.Get(t.Context(), f.admin, view.ID)
		if err != nil || got.AgentOutdated != want {
			t.Errorf("%s: outdated = %v", version, got.AgentOutdated)
		}
	}
}

func TestAgentReportsAreSanitized(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	_, err := f.svc.Enroll(t.Context(), install.Token, csr(t), servers.AgentInfo{
		Version: "1.0\x00", Host: servers.HostInfo{Hostname: "a\x00b\n" + strings.Repeat("x", 1000), Kernel: "\xff\xfe6.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	host := f.store.HostInfo(view.ID)
	if len(host.Hostname) != 255 || strings.ContainsAny(host.Hostname, "\x00\n") || host.Kernel != "6.1" {
		t.Fatalf("%q %q", host.Hostname, host.Kernel)
	}
}

func TestDelete(t *testing.T) {
	f := setup(t)
	view, install := f.register(t, "fra-1")
	credential := f.enroll(t, install.Token)
	f.store.SetApplications(view.ID, 1)
	wantCode(t, f.svc.Delete(t.Context(), f.admin, view.ID), apperr.ResourceInUse)
	f.store.SetApplications(view.ID, 0)
	if err := f.svc.Delete(t.Context(), f.admin, view.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Get(t.Context(), f.admin, view.ID)
	wantCode(t, err, apperr.NotFound)
	wantCode(t, f.svc.Delete(t.Context(), f.admin, view.ID), apperr.NotFound)
	wantCode(t, f.svc.Authenticate(t.Context(), view.ID, credential.Certificate.Serial), apperr.ServerRevoked)
	// The name is free again.
	f.register(t, "fra-1")
}

func TestExpiringCertificatesAndPurge(t *testing.T) {
	f := setup(t)
	_, install := f.register(t, "fra-1")
	f.enroll(t, install.Token)
	f.clock.Advance(25 * 24 * time.Hour)
	if err := f.svc.CheckExpiring(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAuditFailureFailsTheOperation(t *testing.T) {
	f := setup(t)
	f.log.Fail(errors.New("disk full"))
	_, _, err := f.svc.Create(t.Context(), f.admin, servers.NewServer{Name: "a", PublicIPv4: ptr("203.0.113.1")})
	if err == nil {
		t.Fatal("registered without an audit record")
	}
	f.log.Fail(nil)
	if list, _, _ := f.svc.List(t.Context(), f.admin, 50, uuid.Nil); len(list) != 0 {
		t.Fatal("a server was stored without an audit record")
	}
}

func TestInstallCommandWithCustomPort(t *testing.T) {
	f := setup(t)
	logger := slog.New(slog.DiscardHandler)
	public, _ := url.Parse("https://forge.example.com:8443")
	f.svc = servers.NewService(f.store, f.authority, telemetry.NewService(f.metrics, f.clock.Now),
		audit.NewRecorder(f.log, logger), f.connections, logger, f.clock.Now,
		servers.Config{PublicURL: public, AgentPort: "7443", Version: "0.2.0"})
	_, install := f.register(t, "fra-1")
	want := "curl -fsSL https://forge.example.com:8443/install/agent.sh -o agent.sh && sudo sh agent.sh --server forge.example.com:7443 --ca-pin " +
		f.authority.Pin() + " --download-url https://forge.example.com:8443/install"
	if install.Command != want {
		t.Fatalf("command %q", install.Command)
	}
}
