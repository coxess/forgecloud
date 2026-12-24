package connection

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
)

// shortLived makes the certificates that cp issues from now on due for renewal
// at once: 2 of 30 days remain.
func shortLived(cp *agenttest.ControlPlane) {
	cp.CertNotBefore, cp.CertNotAfter = -28*24*time.Hour, 2*24*time.Hour
}

// normal restores certificates that are not due.
func normal(cp *agenttest.ControlPlane) {
	cp.CertNotBefore, cp.CertNotAfter = -5*time.Minute, 30*24*time.Hour
}

func TestClientRenews(t *testing.T) {
	cp := agenttest.New(t)
	shortLived(cp)
	store, old := enrolled(t, cp, "srv-1")
	normal(cp)
	run(t, Options{Server: cp.Addr, Store: store})
	session := cp.Accept(t, within)
	if session.Serial != old.Certificate.SerialNumber.Text(16) {
		t.Fatalf("first stream used serial %s", session.Serial)
	}

	renewed := waitForSerialChange(t, store, old)
	if renewed.ServerID != "srv-1" || renewed.Key.Equal(old.Key) {
		t.Error("renewal must keep the server and use a new key")
	}
	if got := cp.Renewals(); len(got) != 1 || got[0] != "srv-1" {
		t.Errorf("renewals %v", got)
	}

	session.End(nil)
	session = cp.Accept(t, within)
	if session.Serial != renewed.Certificate.SerialNumber.Text(16) {
		t.Errorf("the next stream used serial %s, not the new certificate", session.Serial)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(cp.Renewals()); n != 1 {
		t.Errorf("%d renewals of a certificate that is not due", n)
	}
}

func TestClientRenewsOnSchedule(t *testing.T) {
	cp := agenttest.New(t)
	store, old := enrolled(t, cp, "srv-1")
	// The agent's clock moves on while it runs.
	var offset skewedClock
	timings := fast()
	timings.RenewCheck = 50 * time.Millisecond
	run(t, Options{Server: cp.Addr, Store: store, Timings: timings, Now: offset.now})
	cp.Accept(t, within)
	time.Sleep(200 * time.Millisecond)
	if n := len(cp.Renewals()); n != 0 {
		t.Fatalf("%d renewals of a new certificate", n)
	}
	offset.set(21 * 24 * time.Hour) // a third of the 30 days remains
	waitForSerialChange(t, store, old)
}

func TestClientKeepsIdentityWhenRenewalFails(t *testing.T) {
	foreign := agenttest.New(t)
	tests := map[string]func(cp *agenttest.ControlPlane){
		"control plane error": func(cp *agenttest.ControlPlane) {
			cp.RenewError = status.Error(codes.Unavailable, "database down")
		},
		"another server": func(cp *agenttest.ControlPlane) {
			cp.EditResponse = func(cert *[]byte, _ *[][]byte, _ *string) {
				leaf := parse(t, *cert)
				*cert = cp.Issue(t, leaf.PublicKey, "srv-2", leaf.NotBefore, leaf.NotAfter)
			}
		},
		"a new CA only": func(cp *agenttest.ControlPlane) {
			cp.EditResponse = func(cert *[]byte, bundle *[][]byte, _ *string) {
				leaf := parse(t, *cert)
				*cert = foreign.Issue(t, leaf.PublicKey, "srv-1", leaf.NotBefore, leaf.NotAfter)
				*bundle = [][]byte{foreign.CA().Raw}
			}
		},
	}
	for name, fail := range tests {
		t.Run(name, func(t *testing.T) {
			cp := agenttest.New(t)
			shortLived(cp)
			store, old := enrolled(t, cp, "srv-1")
			normal(cp)
			fail(cp)
			a := run(t, Options{Server: cp.Addr, Store: store})
			session := cp.Accept(t, within)
			// The stream carries on.
			for range 3 {
				receive(t, session)
			}
			time.Sleep(200 * time.Millisecond)
			a.running(t, 0)
			current, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !current.Certificate.Equal(old.Certificate) {
				t.Error("the identity was replaced")
			}
		})
	}
}

// Renewal works with a bundle that holds the old and the new CA, as during a
// rotation.
func TestClientAcceptsRotatingCABundle(t *testing.T) {
	cp := agenttest.New(t)
	other := agenttest.New(t)
	shortLived(cp)
	store, old := enrolled(t, cp, "srv-1")
	normal(cp)
	cp.EditResponse = func(_ *[]byte, bundle *[][]byte, _ *string) { *bundle = append(*bundle, other.CA().Raw) }
	run(t, Options{Server: cp.Addr, Store: store})
	cp.Accept(t, within)
	renewed := waitForSerialChange(t, store, old)
	if len(renewed.Authorities) != 2 {
		t.Errorf("%d authorities", len(renewed.Authorities))
	}
}

func TestClientStopsWhenRenewalIsUnauthenticated(t *testing.T) {
	cp := agenttest.New(t)
	shortLived(cp)
	store, _ := enrolled(t, cp, "srv-1")
	normal(cp)
	cp.RenewError = status.Error(codes.Unauthenticated, "server revoked")
	a := run(t, Options{Server: cp.Addr, Store: store})
	if err := a.wait(t); !errors.Is(err, ErrEnrolmentRequired) {
		t.Fatalf("Run = %v", err)
	}
}

func waitForSerialChange(t *testing.T, store Store, old *Identity) *Identity {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		id, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		if id.Certificate.SerialNumber.Cmp(old.Certificate.SerialNumber) != 0 {
			return id
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the certificate was not renewed")
	return nil
}
