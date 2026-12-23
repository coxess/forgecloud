package pki

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/url"
	"testing"
	"time"
)

func issue(t *testing.T, tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func testCA(t *testing.T, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey) {
	return issue(t, &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, nil, nil)
}

func testLeaf(t *testing.T, now time.Time, ca *x509.Certificate, caKey *ecdsa.PrivateKey) *x509.Certificate {
	leaf, _ := issue(t, &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{"forge.example.com"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, caKey)
	return leaf
}

func TestVerifyPinnedChain(t *testing.T) {
	now := time.Now()
	ca, caKey := testCA(t, now)
	leaf := testLeaf(t, now, ca, caKey)
	rogueCA, rogueKey := testCA(t, now)
	rogueLeaf := testLeaf(t, now, rogueCA, rogueKey)

	tests := []struct {
		name  string
		chain [][]byte
		host  string
		at    time.Time
		ok    bool
	}{
		{"valid", [][]byte{leaf.Raw, ca.Raw}, "forge.example.com", now, true},
		{"wrong host", [][]byte{leaf.Raw, ca.Raw}, "other.example.com", now, false},
		{"expired", [][]byte{leaf.Raw, ca.Raw}, "forge.example.com", now.Add(2 * time.Hour), false},
		{"another CA", [][]byte{rogueLeaf.Raw, rogueCA.Raw}, "forge.example.com", now, false},
		{"rogue leaf beside real CA", [][]byte{rogueLeaf.Raw, ca.Raw}, "forge.example.com", now, false},
		{"rogue chain with real CA appended", [][]byte{rogueLeaf.Raw, rogueCA.Raw, ca.Raw}, "forge.example.com", now, false},
		{"no CA sent", [][]byte{leaf.Raw}, "forge.example.com", now, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VerifyPinnedChain(tc.chain, Pin(ca), tc.host, tc.at)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok = %v", err, tc.ok)
			}
			if tc.ok && !got.Equal(ca) {
				t.Fatal("returned certificate is not the CA")
			}
		})
	}
}

func TestServerIdentity(t *testing.T) {
	cert := &x509.Certificate{URIs: []*url.URL{ServerURI("0198f3a1")}}
	if id, err := ServerIDFromCertificate(cert); err != nil || id != "0198f3a1" {
		t.Fatalf("got %q, %v", id, err)
	}
	for _, bad := range []string{"forgecloud://server/", "forgecloud://server/a/b", "https://server/a", "forgecloud://user/a"} {
		u, err := url.Parse(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ServerIDFromCertificate(&x509.Certificate{URIs: []*url.URL{u}}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestPinFormatAndRenewal(t *testing.T) {
	now := time.Now()
	ca, _ := testCA(t, now)
	if err := ValidatePin(Pin(ca)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "sha256:abc", "md5:" + Pin(ca)[7:], "sha256:" + "Z" + Pin(ca)[8:]} {
		if ValidatePin(bad) == nil {
			t.Errorf("pin %q was accepted", bad)
		}
	}
	c := &x509.Certificate{NotBefore: now, NotAfter: now.Add(AgentCertificateLifetime)}
	if NeedsRenewal(c, now.Add(19*24*time.Hour)) || !NeedsRenewal(c, now.Add(20*24*time.Hour)) {
		t.Error("renewal must start when 10 of 30 days remain")
	}
}
