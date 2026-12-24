package connection

import (
	"crypto/x509"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
	"github.com/coxess/forgecloud/internal/shared/version"
)

func TestEnroll(t *testing.T) {
	cp := agenttest.New(t)
	o := enrollOptions(cp, "srv-1")
	id, err := Enroll(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if id.ServerID != "srv-1" {
		t.Errorf("server ID %q", id.ServerID)
	}
	if !id.Key.PublicKey.Equal(id.Certificate.PublicKey) {
		t.Error("the certificate is not for the local key")
	}
	if len(id.Authorities) != 1 || !id.Authorities[0].Equal(cp.CA()) {
		t.Error("the CA bundle is not the control plane's")
	}
	requests := cp.Enrolments()
	if len(requests) != 1 {
		t.Fatalf("%d enrolments", len(requests))
	}
	info := requests[0].GetAgent()
	if info.GetProtocolMajor() != version.ProtocolMajor || info.GetAgentVersion() != version.Version || info.GetHostname() != "test-host" {
		t.Errorf("agent info %v", info)
	}
	if o.Info.ProtocolMajor != 0 {
		t.Error("Enroll changed the caller's info")
	}
	csr, err := x509.ParseCertificateRequest(requests[0].GetCsrDer())
	if err != nil {
		t.Fatal(err)
	}
	if len(csr.URIs) != 0 || csr.Subject.CommonName != "" {
		t.Error("the request asks for an identity")
	}
}

func TestEnrollChecksThePinBeforeSendingTheToken(t *testing.T) {
	cp := agenttest.New(t)
	other := agenttest.New(t)
	// The test certificate is valid for 127.0.0.1 only.
	elsewhere := agenttest.NewProxyOn(t, "127.0.0.2", cp.Addr)
	tests := map[string]func(*EnrollOptions){
		"pin of another CA":            func(o *EnrollOptions) { o.CAPin = other.Pin },
		"certificate for another host": func(o *EnrollOptions) { o.Server = elsewhere.Addr },
		"server with another CA":       func(o *EnrollOptions) { o.Server = other.Addr },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			o := enrollOptions(cp, "srv-"+name)
			change(&o)
			_, err := Enroll(t.Context(), o)
			if err == nil || !strings.Contains(err.Error(), "certificate") {
				t.Fatalf("err = %v, want a certificate error", err)
			}
			if strings.Contains(err.Error(), o.Token.Expose()) {
				t.Error("the error shows the token")
			}
			if n := len(cp.Enrolments()) + len(other.Enrolments()); n != 0 {
				t.Fatalf("%d enrolment requests reached a server", n)
			}
		})
	}
}

func TestEnrollRefusedToken(t *testing.T) {
	cp := agenttest.New(t)
	o := enrollOptions(cp, "srv-1")
	o.Token = secret.New("fce_" + strings.Repeat("A", 43))
	if _, err := Enroll(t.Context(), o); !errors.Is(err, ErrTokenRefused) {
		t.Errorf("unknown token: err = %v", err)
	}
	o = enrollOptions(cp, "srv-1")
	if _, err := Enroll(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := Enroll(t.Context(), o); !errors.Is(err, ErrTokenRefused) {
		t.Errorf("used token: err = %v", err)
	}
}

func TestEnrollRejectsBadInput(t *testing.T) {
	cp := agenttest.New(t)
	tests := map[string]func(*EnrollOptions){
		"address without port": func(o *EnrollOptions) { o.Server = "forge.example.com" },
		"address with scheme":  func(o *EnrollOptions) { o.Server = "https://forge.example.com:7443" },
		"port zero":            func(o *EnrollOptions) { o.Server = "forge.example.com:0" },
		"malformed pin":        func(o *EnrollOptions) { o.CAPin = "sha256:abc" },
		"empty token":          func(o *EnrollOptions) { o.Token = secret.String{} },
		"truncated token":      func(o *EnrollOptions) { o.Token = secret.New(o.Token.Expose()[:40]) },
		"bootstrap token":      func(o *EnrollOptions) { o.Token = secret.New("fcb_" + strings.Repeat("A", 43)) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			o := enrollOptions(cp, "srv-1")
			change(&o)
			if _, err := Enroll(t.Context(), o); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if n := len(cp.Enrolments()); n != 0 {
		t.Fatalf("%d requests sent", n)
	}
}

func TestEnrollRejectsDamagedResponses(t *testing.T) {
	foreign := agenttest.New(t)
	tests := map[string]func(t *testing.T, cp *agenttest.ControlPlane, cert *[]byte, bundle *[][]byte, id *string){
		"another server ID": func(_ *testing.T, _ *agenttest.ControlPlane, _ *[]byte, _ *[][]byte, id *string) {
			*id = "srv-2"
		},
		"no server ID": func(_ *testing.T, _ *agenttest.ControlPlane, _ *[]byte, _ *[][]byte, id *string) {
			*id = ""
		},
		"certificate for another key": func(t *testing.T, cp *agenttest.ControlPlane, cert *[]byte, _ *[][]byte, _ *string) {
			key, err := pki.GenerateKey()
			if err != nil {
				t.Error(err)
				return
			}
			leaf := parse(t, *cert)
			*cert = cp.Issue(t, &key.PublicKey, "srv-1", leaf.NotBefore, leaf.NotAfter)
		},
		"certificate from another CA": func(t *testing.T, _ *agenttest.ControlPlane, cert *[]byte, _ *[][]byte, _ *string) {
			leaf := parse(t, *cert)
			*cert = foreign.Issue(t, leaf.PublicKey, "srv-1", leaf.NotBefore, leaf.NotAfter)
		},
		"chain without the pinned CA": func(t *testing.T, _ *agenttest.ControlPlane, cert *[]byte, bundle *[][]byte, _ *string) {
			leaf := parse(t, *cert)
			*cert = foreign.Issue(t, leaf.PublicKey, "srv-1", leaf.NotBefore, leaf.NotAfter)
			*bundle = [][]byte{foreign.CA().Raw}
		},
		"leaf in the bundle": func(_ *testing.T, _ *agenttest.ControlPlane, cert *[]byte, bundle *[][]byte, _ *string) {
			*bundle = append(*bundle, *cert)
		},
		"empty bundle": func(_ *testing.T, _ *agenttest.ControlPlane, _ *[]byte, bundle *[][]byte, _ *string) {
			*bundle = nil
		},
		"garbage certificate": func(_ *testing.T, _ *agenttest.ControlPlane, cert *[]byte, _ *[][]byte, _ *string) {
			*cert = []byte("not a certificate")
		},
	}
	for name, damage := range tests {
		t.Run(name, func(t *testing.T) {
			cp := agenttest.New(t)
			cp.EditResponse = func(cert *[]byte, bundle *[][]byte, id *string) { damage(t, cp, cert, bundle, id) }
			id, err := Enroll(t.Context(), enrollOptions(cp, "srv-1"))
			if err == nil {
				t.Fatalf("accepted an identity for %q", id.ServerID)
			}
		})
	}
}

func parse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Error(err)
		return &x509.Certificate{}
	}
	return cert
}

func TestStore(t *testing.T) {
	cp := agenttest.New(t)
	id, err := Enroll(t.Context(), enrollOptions(cp, "srv-1"))
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir() + "/identity")
	if _, err := store.Load(); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("empty store: err = %v", err)
	}
	if err := store.Save(id); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{store.Path(): 0o600, strings.TrimSuffix(store.Path(), "/"+IdentityFile): 0o700} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), want)
		}
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ServerID != id.ServerID || !got.Key.Equal(id.Key) || !got.Certificate.Equal(id.Certificate) ||
		len(got.Authorities) != 1 || !got.Authorities[0].Equal(id.Authorities[0]) {
		t.Error("the loaded identity differs")
	}

	if err := os.Chmod(store.Path(), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil || errors.Is(err, ErrNotEnrolled) {
		t.Errorf("group readable file: err = %v", err)
	}
	if err := os.Chmod(store.Path(), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil || errors.Is(err, ErrNotEnrolled) {
		t.Errorf("truncated file: err = %v", err)
	}
}
