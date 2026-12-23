// Package pki holds the certificate rules shared by the Control Plane and the
// agent. See docs/05-security/security-architecture.md.
package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// AgentCertificateLifetime is how long an agent certificate is valid.
	AgentCertificateLifetime = 30 * 24 * time.Hour

	uriScheme = "forgecloud"
	uriHost   = "server"
	pinPrefix = "sha256:"
)

// GenerateKey creates an ECDSA P-256 key.
func GenerateKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// NewCSR returns a DER certificate request proving possession of key. It
// carries no identity, because the Control Plane assigns one.
func NewCSR(key crypto.Signer) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
}

// ServerURI is the identity placed in an agent certificate.
func ServerURI(serverID string) *url.URL {
	return &url.URL{Scheme: uriScheme, Host: uriHost, Path: "/" + serverID}
}

// ServerIDFromCertificate returns the server ID from a verified agent
// certificate. Exactly one URI of the expected form is accepted.
func ServerIDFromCertificate(cert *x509.Certificate) (string, error) {
	if len(cert.URIs) != 1 {
		return "", errors.New("certificate must carry exactly one URI")
	}
	u := cert.URIs[0]
	id := strings.TrimPrefix(u.Path, "/")
	if u.Scheme != uriScheme || u.Host != uriHost || id == "" || strings.Contains(id, "/") {
		return "", fmt.Errorf("unexpected certificate identity %q", u)
	}
	return id, nil
}

// Pin is "sha256:" followed by the hex SHA-256 of the public key information.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return pinPrefix + hex.EncodeToString(sum[:])
}

// ValidatePin checks the textual form of a pin.
func ValidatePin(pin string) error {
	digest, ok := strings.CutPrefix(pin, pinPrefix)
	if b, err := hex.DecodeString(digest); !ok || err != nil || len(b) != sha256.Size || digest != strings.ToLower(digest) {
		return errors.New("CA pin must be sha256: followed by 64 lower-case hex digits")
	}
	return nil
}

// VerifyPinnedChain accepts a server chain only if it ends in a CA whose public
// key matches pin and the leaf is valid for serverName. It returns that CA.
// The agent uses it at enrolment, before it has a trust store.
func VerifyPinnedChain(rawCerts [][]byte, pin, serverName string, now time.Time) (*x509.Certificate, error) {
	if len(rawCerts) < 2 {
		return nil, errors.New("server must send its certificate and the CA certificate")
	}
	certs := make([]*x509.Certificate, len(rawCerts))
	for i, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return nil, fmt.Errorf("parse server certificate: %w", err)
		}
		certs[i] = c
	}
	var ca *x509.Certificate
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		if ca == nil && c.IsCA && Pin(c) == pin {
			ca = c
			continue
		}
		intermediates.AddCert(c)
	}
	if ca == nil {
		return nil, errors.New("no CA certificate in the chain matches the pin")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, err := certs[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       serverName,
		CurrentTime:   now,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return nil, fmt.Errorf("verify server certificate: %w", err)
	}
	return ca, nil
}

// NeedsRenewal reports whether a third of the lifetime or less remains.
func NeedsRenewal(cert *x509.Certificate, now time.Time) bool {
	lifetime := cert.NotAfter.Sub(cert.NotBefore)
	return cert.NotAfter.Sub(now) <= lifetime/3
}

// EncodeKeyPEM encodes a private key in PKCS#8 form.
func EncodeKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParseKeyPEM reads a key written by EncodeKeyPEM.
func ParseKeyPEM(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("no PEM private key found")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not ECDSA")
	}
	return ec, nil
}

// EncodeCertificatesPEM concatenates DER certificates as PEM blocks.
func EncodeCertificatesPEM(ders ...[]byte) []byte {
	var out []byte
	for _, der := range ders {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return out
}

// ParseCertificatesPEM reads one or more certificates.
func ParseCertificatesPEM(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("unexpected PEM block %q", block.Type)
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("no PEM certificate found")
	}
	return certs, nil
}
