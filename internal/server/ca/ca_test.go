package ca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

func box(t *testing.T, b byte) *secrets.Box {
	t.Helper()
	ring, err := secrets.ParseKeyring(secret.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	return secrets.NewBox(ring)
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

func TestCreateAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if _, err := Load(dir, box(t, 1), time.Now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty directory: %v", err)
	}
	created, err := Create(dir, box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir, box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if created.Pin() != loaded.Pin() || pki.ValidatePin(loaded.Pin()) != nil {
		t.Fatalf("pins %q and %q", created.Pin(), loaded.Pin())
	}
	info, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("key mode %v", info.Mode())
	}
	raw, _ := os.ReadFile(filepath.Join(dir, KeyFile))
	if bytes.Contains(raw, []byte("PRIVATE KEY")) {
		t.Fatal("the key is stored unencrypted")
	}
	if _, err := Create(dir, box(t, 1), time.Now); err == nil {
		t.Fatal("Create replaced an existing CA")
	}
	if _, err := Load(dir, box(t, 2), time.Now); err == nil {
		t.Fatal("loaded with another master key")
	}
	if _, err := Load(dir, box(t, 1), func() time.Time { return time.Now().Add(11 * 365 * 24 * time.Hour) }); err == nil {
		t.Fatal("loaded an expired CA")
	}
}

func TestLoadRefusesIncompleteOrExposedFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := Create(dir, box(t, 1), time.Now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, KeyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, box(t, 1), time.Now); err == nil {
		t.Fatal("loaded a key readable by others")
	}
	if err := os.Remove(filepath.Join(dir, KeyFile)); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir, box(t, 1), time.Now)
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("certificate without key: %v", err)
	}
}

func TestIssueAgent(t *testing.T) {
	authority, err := Create(t.TempDir(), box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	// A request asking for another identity gets the assigned one.
	key, _ := pki.GenerateKey()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		DNSNames: []string{"evil.example"},
		URIs:     []*url.URL{pki.ServerURI("someone-else")},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := authority.IssueAgent(der, "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(issued.DER)
	if err != nil {
		t.Fatal(err)
	}
	id, err := pki.ServerIDFromCertificate(cert)
	if err != nil || id != "0198f3a1-5d6e-7f80-91a2-b3c4d5e6f708" {
		t.Fatalf("identity %q %v", id, err)
	}
	if len(cert.DNSNames) != 0 || cert.IsCA {
		t.Fatal("request fields leaked into the certificate")
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: authority.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: authority.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Fatal("an agent certificate is accepted as a server certificate")
	}
	lifetime := issued.NotAfter.Sub(time.Now())
	if lifetime > pki.AgentCertificateLifetime || lifetime < pki.AgentCertificateLifetime-time.Minute {
		t.Fatalf("lifetime %v", lifetime)
	}
	if issued.Serial != Serial(cert) || len(issued.PublicKeySHA256) != 32 {
		t.Fatal("serial or key digest wrong")
	}
	if pki.NeedsRenewal(cert, time.Now()) || !pki.NeedsRenewal(cert, time.Now().Add(21*24*time.Hour)) {
		t.Fatal("renewal window wrong")
	}
}

func TestIssueAgentRejectsBadRequests(t *testing.T) {
	authority, err := Create(t.TempDir(), box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaCSR, _ := pki.NewCSR(rsaKey)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384CSR, _ := pki.NewCSR(p384)
	tampered := csr(t)
	tampered[len(tampered)-1] ^= 0x01
	for name, der := range map[string][]byte{
		"empty":    nil,
		"garbage":  []byte("not a request"),
		"rsa":      rsaCSR,
		"p384":     p384CSR,
		"tampered": tampered,
	} {
		if _, err := authority.IssueAgent(der, "id"); !errors.Is(err, ErrInvalidCSR) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestIssueGatewayPassesPinVerification(t *testing.T) {
	authority, err := Create(t.TempDir(), box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"forge.example.com", "203.0.113.10", "::1", "localhost"} {
		cert, err := authority.IssueGateway(host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pki.VerifyPinnedChain(cert.Certificate, authority.Pin(), host, time.Now()); err != nil {
			t.Errorf("%s: %v", host, err)
		}
		if _, err := pki.VerifyPinnedChain(cert.Certificate, authority.Pin(), "other.example.com", time.Now()); err == nil {
			t.Errorf("%s: accepted for another name", host)
		}
	}
	other, err := Create(t.TempDir(), box(t, 1), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := authority.IssueGateway("forge.example.com")
	if _, err := pki.VerifyPinnedChain(cert.Certificate, other.Pin(), "forge.example.com", time.Now()); err == nil {
		t.Fatal("accepted with the pin of another CA")
	}
	if _, err := authority.IssueGateway(""); err == nil {
		t.Fatal("issued without a host")
	}
}
