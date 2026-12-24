package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Operations used by the agent gateway. The gateway takes the server ID from the
// verified client certificate, never from a message.

var (
	errEnrollmentRefused = apperr.New(apperr.EnrollmentRefused, "The enrolment token is unknown, used or expired.")
	errIdentityRefused   = apperr.New(apperr.ServerRevoked, "This agent identity is not accepted. Enrol the server again.")
)

// Credential is an issued agent identity.
type Credential struct {
	ServerID       uuid.UUID
	CertificateDER []byte
	CABundleDER    [][]byte
	Certificate    Certificate
}

// Enroll exchanges a one time token and a certificate request for an identity.
// Earlier certificates of the server stop working.
func (s *Service) Enroll(ctx context.Context, token secret.String, csrDER []byte, agent AgentInfo) (Credential, error) {
	agent = sanitize(agent)
	now := s.now()
	refuse := func() (Credential, error) {
		event := audit.New(ctx, now, "server.enroll", "server").As(audit.Failure).With("hostname", agent.Host.Hostname)
		event.ActorType = audit.ActorAgent
		if err := s.audit.Record(ctx, event); err != nil {
			return Credential{}, err
		}
		return Credential{}, errEnrollmentRefused
	}
	if !secrets.ValidToken(secrets.EnrollmentTokenPrefix, token.Expose()) {
		return refuse()
	}
	hash := secrets.HashToken(token.Expose())
	serverID, err := s.store.FindEnrollmentToken(ctx, hash, now)
	if errors.Is(err, ErrInvalidToken) {
		return refuse()
	}
	if err != nil {
		return Credential{}, fmt.Errorf("look up enrolment token: %w", err)
	}

	// Signed before the token is consumed, so a bad request can be retried. The
	// certificate is only handed out if the token is then consumed.
	credential, err := s.issue(serverID, csrDER)
	if err != nil {
		return Credential{}, err
	}
	event := audit.New(ctx, now, "server.enroll", "server").ByAgent(serverID).On(serverID).
		With("serial", credential.Certificate.Serial).
		With("hostname", agent.Host.Hostname).
		With("agent_version", agent.Version)
	err = s.store.Enroll(ctx, Enrollment{TokenHash: hash, Now: now, Certificate: credential.Certificate, Agent: agent}, event)
	if errors.Is(err, ErrInvalidToken) {
		return refuse()
	}
	if err != nil {
		return Credential{}, fmt.Errorf("enrol server: %w", err)
	}
	s.audit.Committed(ctx, event)
	s.connections.Disconnect(serverID, ErrRevoked)
	s.log.InfoContext(ctx, "server enrolled", slog.String("server_id", serverID.String()))
	return credential, nil
}

// Renew issues a new certificate to a connected agent. The previous one stays
// valid until it expires, in case the agent cannot save the new one.
func (s *Service) Renew(ctx context.Context, serverID uuid.UUID, csrDER []byte) (Credential, error) {
	credential, err := s.issue(serverID, csrDER)
	if err != nil {
		return Credential{}, err
	}
	event := audit.New(ctx, s.now(), "server.certificate.renew", "server").ByAgent(serverID).On(serverID).
		With("serial", credential.Certificate.Serial)
	err = s.store.AddCertificate(ctx, credential.Certificate, event)
	if errors.Is(err, ErrRevoked) {
		return Credential{}, errIdentityRefused
	}
	if err != nil {
		return Credential{}, fmt.Errorf("renew certificate: %w", err)
	}
	s.audit.Committed(ctx, event)
	return credential, nil
}

func (s *Service) issue(serverID uuid.UUID, csrDER []byte) (Credential, error) {
	issued, err := s.authority.IssueAgent(csrDER, serverID.String())
	if errors.Is(err, ca.ErrInvalidCSR) {
		return Credential{}, apperr.InvalidField("csr_der", "invalid_csr", err.Error())
	}
	if err != nil {
		return Credential{}, err
	}
	return Credential{
		ServerID:       serverID,
		CertificateDER: issued.DER,
		CABundleDER:    s.authority.BundleDER(),
		Certificate: Certificate{
			Serial:          issued.Serial,
			ServerID:        serverID,
			PublicKeySHA256: issued.PublicKeySHA256,
			NotAfter:        issued.NotAfter,
		},
	}, nil
}

// Authenticate checks the serial number and server state behind a verified
// client certificate.
func (s *Service) Authenticate(ctx context.Context, serverID uuid.UUID, serial string) error {
	status, err := s.store.CertificateStatus(ctx, serial)
	if errors.Is(err, ErrNotFound) {
		return errIdentityRefused
	}
	if err != nil {
		return fmt.Errorf("check certificate: %w", err)
	}
	if status.ServerID != serverID || status.Revoked || status.ServerDeleted || status.ServerStatus == Revoked {
		return errIdentityRefused
	}
	return nil
}

// Connected marks a server online when its stream opens.
func (s *Service) Connected(ctx context.Context, serverID uuid.UUID, agent AgentInfo, appliedGeneration int64) error {
	err := s.store.Connected(ctx, serverID, sanitize(agent), appliedGeneration, s.now())
	return agentError("record connection", err)
}

// Heartbeat keeps a server online and records its resource use. The time of
// receipt is used, since agent clocks may be wrong.
func (s *Service) Heartbeat(ctx context.Context, serverID uuid.UUID, sample telemetry.Sample) error {
	now := s.now()
	if err := s.store.Heartbeat(ctx, serverID, now); err != nil {
		return agentError("record heartbeat", err)
	}
	sample.SampledAt = now
	// A lost metric row must not drop the stream.
	if err := s.metrics.Record(ctx, serverID, sample); err != nil {
		s.log.WarnContext(ctx, "metric sample not stored", slog.String("server_id", serverID.String()), slog.Any("error", err))
	}
	return nil
}

// Alive keeps a server online when a heartbeat carries no resource use.
func (s *Service) Alive(ctx context.Context, serverID uuid.UUID) error {
	return agentError("record heartbeat", s.store.Heartbeat(ctx, serverID, s.now()))
}

// RoutesApplied records the outcome of a route snapshot on the server.
func (s *Service) RoutesApplied(ctx context.Context, serverID uuid.UUID, generation int64, problem string) error {
	return agentError("record applied routes", s.store.RoutesApplied(ctx, serverID, generation, clean(problem, 1000)))
}

// SweepSilent marks servers offline after SilenceTimeout without a message and
// closes their streams.
func (s *Service) SweepSilent(ctx context.Context) error {
	ids, err := s.store.MarkSilentOffline(ctx, s.now().Add(-SilenceTimeout))
	if err != nil {
		return fmt.Errorf("mark silent servers offline: %w", err)
	}
	for _, id := range ids {
		s.log.InfoContext(ctx, "server offline", slog.String("server_id", id.String()))
		s.connections.Disconnect(id, ErrSilent)
	}
	return nil
}

// CheckExpiring warns about agents that have not renewed in time.
func (s *Service) CheckExpiring(ctx context.Context) error {
	expiring, err := s.store.Expiring(ctx, s.now().Add(expiryWarning))
	if err != nil {
		return fmt.Errorf("find expiring certificates: %w", err)
	}
	for _, e := range expiring {
		s.log.WarnContext(ctx, "agent certificate expires soon or has expired, the server may need to be enrolled again",
			slog.String("server_id", e.ServerID.String()), slog.Time("not_after", e.NotAfter),
			slog.Duration("lifetime", pki.AgentCertificateLifetime))
	}
	return nil
}

// Purge removes old enrolment tokens.
func (s *Service) Purge(ctx context.Context) error {
	if err := s.store.PurgeEnrollmentTokens(ctx, s.now().Add(-expiredRetention)); err != nil {
		return fmt.Errorf("purge enrolment tokens: %w", err)
	}
	return nil
}

func agentError(operation string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrRevoked):
		return errIdentityRefused
	default:
		return fmt.Errorf("%s: %w", operation, err)
	}
}

// sanitize bounds what an agent reports. PostgreSQL rejects NUL bytes, and
// control characters have no place in these fields.
func sanitize(a AgentInfo) AgentInfo {
	a.Version = clean(a.Version, 64)
	h := &a.Host
	for _, field := range []*string{&h.Hostname, &h.OS, &h.Arch, &h.Kernel, &h.DockerVersion} {
		*field = clean(*field, 255)
	}
	return a
}

func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "")
	}
	return s
}
