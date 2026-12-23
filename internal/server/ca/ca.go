// Package ca is the private certificate authority of the Control Plane. It is
// used only for agent and gateway certificates. See
// docs/05-security/security-architecture.md.
package ca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/pki"
)

const (
	// CertificateFile holds the trust bundle. The first certificate signs, any
	// further ones are trusted during a CA rotation.
	CertificateFile = "ca.crt"
	// KeyFile holds the CA private key, encrypted with the master key.
	KeyFile = "ca.key.enc"

	caLifetime = 10 * 365 * 24 * time.Hour
	// GatewayCertificateLifetime is how long the port 7443 certificate is valid.
	GatewayCertificateLifetime = 90 * 24 * time.Hour
	// clockSkew backdates certificates so that a slightly slow clock accepts them.
	clockSkew = 5 * time.Minute
)

var (
	// ErrNotFound means the directory holds no CA.
	ErrNotFound = errors.New("no certificate authority found")
	// ErrInvalidCSR means a certificate request was refused.
	ErrInvalidCSR = errors.New("invalid certificate request")
)

// Authority signs certificates.
type Authority struct {
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	bundle []*x509.Certificate
	now    func() time.Time
}

// Issued is a new agent certificate.
type Issued struct {
	DER             []byte
	Serial          string
	PublicKeySHA256 []byte
	NotAfter        time.Time
}

// Serial is the textual form of a certificate serial number used in the database.
func Serial(cert *x509.Certificate) string { return cert.SerialNumber.Text(16) }

// Load reads the CA from dir. It returns ErrNotFound when neither file exists.
func Load(dir string, box *secrets.Box, now func() time.Time) (*Authority, error) {
	certPath, keyPath := filepath.Join(dir, CertificateFile), filepath.Join(dir, KeyFile)
	certPEM, certErr := os.ReadFile(certPath)
	_, keyErr := os.Stat(keyPath)
	switch {
	case errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist):
		return nil, ErrNotFound
	case certErr != nil:
		return nil, fmt.Errorf("read CA certificate: %w", certErr)
	case keyErr != nil:
		return nil, fmt.Errorf("read CA key: %w", keyErr)
	}
	bundle, err := pki.ParseCertificatesPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", certPath, err)
	}
	cert := bundle[0]
	if !cert.IsCA {
		return nil, fmt.Errorf("%s does not hold a CA certificate", certPath)
	}
	if now().After(cert.NotAfter) {
		return nil, fmt.Errorf("the CA certificate expired on %s", cert.NotAfter.Format(time.RFC3339))
	}
	sealed, err := readPrivate(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read CA key: %w", err)
	}
	keyPEM, err := box.Open(sealed, keyAAD(cert))
	if err != nil {
		return nil, fmt.Errorf("decrypt CA key, is the master key correct: %w", err)
	}
	defer clear(keyPEM)
	key, err := pki.ParseKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse CA key: %w", err)
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, errors.New("the CA key does not match the CA certificate")
	}
	return &Authority{cert: cert, key: key, bundle: bundle, now: now}, nil
}

// Create makes a new CA in dir. It never replaces existing files.
func Create(dir string, box *secrets.Box, now func() time.Time) (*Authority, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CA directory: %w", err)
	}
	key, err := pki.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	t := now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ForgeCloud internal CA"},
		NotBefore:             t.Add(-clockSkew),
		NotAfter:              t.Add(caLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyPEM, err := pki.EncodeKeyPEM(key)
	if err != nil {
		return nil, err
	}
	defer clear(keyPEM)
	sealed, err := box.Seal(keyPEM, keyAAD(cert))
	if err != nil {
		return nil, fmt.Errorf("encrypt CA key: %w", err)
	}
	// The key is written first, so that a certificate never exists without it.
	if err := writeNew(filepath.Join(dir, KeyFile), sealed, 0o600); err != nil {
		return nil, fmt.Errorf("write CA key: %w", err)
	}
	if err := writeNew(filepath.Join(dir, CertificateFile), pki.EncodeCertificatesPEM(der), 0o644); err != nil {
		return nil, fmt.Errorf("write CA certificate: %w", err)
	}
	return &Authority{cert: cert, key: key, bundle: []*x509.Certificate{cert}, now: now}, nil
}

// Pin identifies the signing CA to an agent that has no trust store yet.
func (a *Authority) Pin() string { return pki.Pin(a.cert) }

// BundleDER returns every trusted CA certificate, the signing one first.
func (a *Authority) BundleDER() [][]byte {
	ders := make([][]byte, len(a.bundle))
	for i, c := range a.bundle {
		ders[i] = c.Raw
	}
	return ders
}

// Pool is the set of trusted CA certificates.
func (a *Authority) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	for _, c := range a.bundle {
		pool.AddCert(c)
	}
	return pool
}

// IssueAgent signs a client certificate for a server. Only the public key is
// taken from the request. Any identity it asks for is ignored.
func (a *Authority) IssueAgent(csrDER []byte, serverID string) (Issued, error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return Issued{}, fmt.Errorf("%w: cannot parse", ErrInvalidCSR)
	}
	if err := csr.CheckSignature(); err != nil {
		return Issued{}, fmt.Errorf("%w: bad signature", ErrInvalidCSR)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return Issued{}, fmt.Errorf("%w: the key must be ECDSA P-256", ErrInvalidCSR)
	}
	serial, err := newSerial()
	if err != nil {
		return Issued{}, err
	}
	t := a.now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ForgeCloud agent"},
		URIs:                  []*url.URL{pki.ServerURI(serverID)},
		NotBefore:             t.Add(-clockSkew),
		NotAfter:              a.capped(t.Add(pki.AgentCertificateLifetime)),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, pub, a.key)
	if err != nil {
		return Issued{}, fmt.Errorf("sign agent certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return Issued{}, err
	}
	digest := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return Issued{DER: der, Serial: Serial(cert), PublicKeySHA256: digest[:], NotAfter: cert.NotAfter}, nil
}

// IssueGateway creates the server certificate for port 7443. host is a DNS name
// or an IP address. The chain holds the leaf and the signing CA, which is what
// an enrolling agent needs to check the CA pin.
func (a *Authority) IssueGateway(host string) (*tls.Certificate, error) {
	if host == "" {
		return nil, errors.New("gateway certificate needs a host name")
	}
	key, err := pki.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate gateway key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	t := a.now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ForgeCloud gateway"},
		NotBefore:             t.Add(-clockSkew),
		NotAfter:              a.capped(t.Add(GatewayCertificateLifetime)),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("sign gateway certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key, Leaf: leaf}, nil
}

// capped keeps a certificate from outliving its issuer.
func (a *Authority) capped(t time.Time) time.Time {
	if t.After(a.cert.NotAfter) {
		return a.cert.NotAfter
	}
	return t
}

func keyAAD(cert *x509.Certificate) []byte {
	return secrets.AAD("internal_ca", "private_key", pki.Pin(cert))
}

func newSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("generate serial number: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}

// readPrivate applies the rule for secret files: no access for group or others.
func readPrivate(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %#o, expected no access for group or others", path, perm)
	}
	return os.ReadFile(path)
}

func writeNew(path string, data []byte, mode fs.FileMode) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}
