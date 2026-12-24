// Package connection is everything the agent does with the Control Plane:
// enrolment, the mTLS stream with its heartbeat and reconnection, and
// certificate renewal. See docs/02-architecture/agent-protocol.md.
package connection

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	"github.com/coxess/forgecloud/internal/shared/config"
	"github.com/coxess/forgecloud/internal/shared/pki"
)

// IdentityFile holds the private key, the client certificate and the trusted CA
// certificates, in that order. It is a single file so that a renewal replaces
// all of them in one rename, and a crash can never leave a key beside the wrong
// certificate.
const IdentityFile = "identity.pem"

// ErrNotEnrolled means there is no identity yet.
var ErrNotEnrolled = errors.New("this server is not enrolled")

// Identity is an enrolled agent's credential.
type Identity struct {
	ServerID    string
	Key         *ecdsa.PrivateKey
	Certificate *x509.Certificate
	// Authorities is the only trust store used for the Control Plane. It holds
	// more than one certificate only during a CA rotation.
	Authorities []*x509.Certificate
}

func (id *Identity) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	for _, ca := range id.Authorities {
		pool.AddCert(ca)
	}
	return pool
}

func (id *Identity) tlsCertificate() *tls.Certificate {
	return &tls.Certificate{Certificate: [][]byte{id.Certificate.Raw}, PrivateKey: id.Key, Leaf: id.Certificate}
}

// newIdentity accepts leaf only if it belongs to key, names a server and chains
// to one of the authorities at the time now.
func newIdentity(key *ecdsa.PrivateKey, leaf *x509.Certificate, authorities []*x509.Certificate, now time.Time) (*Identity, error) {
	if !key.PublicKey.Equal(leaf.PublicKey) {
		return nil, errors.New("the certificate is not for our private key")
	}
	serverID, err := pki.ServerIDFromCertificate(leaf)
	if err != nil {
		return nil, err
	}
	if len(authorities) == 0 {
		return nil, errors.New("the CA bundle is empty")
	}
	for _, ca := range authorities {
		if !ca.BasicConstraintsValid || !ca.IsCA {
			return nil, errors.New("the CA bundle holds a certificate that is not a CA")
		}
	}
	id := &Identity{ServerID: serverID, Key: key, Certificate: leaf, Authorities: authorities}
	// A clock slightly behind the issuer must not reject a fresh certificate.
	if now.Before(leaf.NotBefore) {
		now = leaf.NotBefore
	}
	_, err = leaf.Verify(x509.VerifyOptions{
		Roots:       id.pool(),
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return nil, fmt.Errorf("verify client certificate: %w", err)
	}
	return id, nil
}

// issued turns an enrolment or renewal response into an identity, checking that
// the certificate is for key and for serverID.
func issued(key *ecdsa.PrivateKey, certDER []byte, bundleDER [][]byte, serverID string, now time.Time) (*Identity, error) {
	leaf, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("parse client certificate: %w", err)
	}
	authorities := make([]*x509.Certificate, len(bundleDER))
	for i, der := range bundleDER {
		if authorities[i], err = x509.ParseCertificate(der); err != nil {
			return nil, fmt.Errorf("parse CA certificate: %w", err)
		}
	}
	id, err := newIdentity(key, leaf, authorities, now)
	if err != nil {
		return nil, err
	}
	if serverID == "" || id.ServerID != serverID {
		return nil, fmt.Errorf("the certificate names server %q, expected %q", id.ServerID, serverID)
	}
	return id, nil
}

// Store keeps the identity in a directory readable by root only.
type Store struct{ dir string }

// NewStore returns the store for dir.
func NewStore(dir string) Store { return Store{dir: dir} }

// Path is the identity file.
func (s Store) Path() string { return filepath.Join(s.dir, IdentityFile) }

// Load returns ErrNotEnrolled when there is no identity. A file that others can
// read is refused. An expired certificate is returned as it is.
func (s Store) Load() (*Identity, error) {
	data, err := config.ReadSecretFile(s.Path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotEnrolled
	}
	if err != nil {
		return nil, fmt.Errorf("read identity: %w", err)
	}
	id, err := parseIdentity([]byte(data.Expose()))
	if err != nil {
		return nil, fmt.Errorf("parse identity %s: %w", s.Path(), err)
	}
	return id, nil
}

func parseIdentity(data []byte) (*Identity, error) {
	key, err := pki.ParseKeyPEM(data)
	if err != nil {
		return nil, err
	}
	_, rest := pem.Decode(data)
	certs, err := pki.ParseCertificatesPEM(rest)
	if err != nil {
		return nil, err
	}
	return newIdentity(key, certs[0], certs[1:], certs[0].NotBefore)
}

// Save replaces the stored identity atomically.
func (s Store) Save(id *Identity) error {
	keyPEM, err := pki.EncodeKeyPEM(id.Key)
	if err != nil {
		return fmt.Errorf("encode private key: %w", err)
	}
	ders := [][]byte{id.Certificate.Raw}
	for _, ca := range id.Authorities {
		ders = append(ders, ca.Raw)
	}
	if err := atomicfile.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create identity directory: %w", err)
	}
	if err := atomicfile.Write(s.Path(), append(keyPEM, pki.EncodeCertificatesPEM(ders...)...), 0o600); err != nil {
		return fmt.Errorf("save identity: %w", err)
	}
	return nil
}
