package connection

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// ErrTokenRefused means the Control Plane does not accept the enrolment token.
var ErrTokenRefused = errors.New("the enrolment token is unknown, already used or expired")

var tokenForm = regexp.MustCompile(`^fce_[A-Za-z0-9_-]{43}$`)

// ValidToken reports whether token has the form of an enrolment token, so that
// a copy and paste mistake is caught before anything is sent.
func ValidToken(token secret.String) bool { return tokenForm.MatchString(token.Expose()) }

// EnrollOptions describes one enrolment.
type EnrollOptions struct {
	// Server is the gateway address as host:port.
	Server string
	// CAPin is "sha256:" followed by the hex digest of the CA public key.
	CAPin string
	Token secret.String
	Info  *agentv1.AgentInfo
	// Timeout covers connecting and the call. The default is 30 s.
	Timeout time.Duration
	// Now is the clock used to check certificates. The default is time.Now.
	Now func() time.Time
}

// Enroll creates a key on this machine and exchanges the token for a client
// certificate. The key never leaves the machine. The result is not saved.
//
// The call is not retried: the Control Plane consumes the token, so only the
// person holding a new one can safely try again.
func Enroll(ctx context.Context, o EnrollOptions) (*Identity, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Second
	}
	host, err := ServerHost(o.Server)
	if err != nil {
		return nil, err
	}
	if err := pki.ValidatePin(o.CAPin); err != nil {
		return nil, err
	}
	if !ValidToken(o.Token) {
		return nil, errors.New("the enrolment token must be fce_ followed by 43 characters")
	}
	key, err := pki.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate private key: %w", err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		return nil, fmt.Errorf("create certificate request: %w", err)
	}

	conn, err := dial(o.Server, pinnedTLS(host, o.CAPin, o.Now), keepalive.ClientParameters{})
	if err != nil {
		return nil, fmt.Errorf("prepare connection: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	res, err := agentv1.NewEnrollmentServiceClient(conn).Enroll(ctx, &agentv1.EnrollRequest{
		Token:  o.Token.Expose(),
		CsrDer: csr,
		Agent:  agentInfo(o.Info),
	})
	switch {
	case status.Code(err) == codes.PermissionDenied:
		return nil, ErrTokenRefused
	case err != nil:
		return nil, fmt.Errorf("enrol with %s: %w", o.Server, err)
	}
	id, err := issued(key, res.GetCertificateDer(), res.GetCaBundleDer(), res.GetServerId(), o.Now())
	if err != nil {
		return nil, fmt.Errorf("enrolment response: %w", err)
	}
	pinned := func(ca *x509.Certificate) bool { return pki.Pin(ca) == o.CAPin }
	if !slices.ContainsFunc(id.Authorities, pinned) {
		return nil, errors.New("enrolment response: the CA bundle does not contain the pinned CA")
	}
	return id, nil
}
