// Package servers owns server registration, enrolment, certificates and status.
// See docs/04-api/server-management.md and docs/02-architecture/remote-agent.md.
package servers

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
)

const (
	// EnrollmentTokenLifetime is how long an install command works.
	EnrollmentTokenLifetime = 30 * time.Minute
	// SilenceTimeout marks a server offline when nothing was heard for this long.
	SilenceTimeout = 45 * time.Second
	// SweepInterval is how often silent servers are looked for.
	SweepInterval = 15 * time.Second
	// expiryWarning is how long before expiry an unrenewed agent is reported.
	expiryWarning = 7 * 24 * time.Hour
	// expiredRetention keeps used enrolment tokens for a while.
	expiredRetention = 7 * 24 * time.Hour
)

// Status is the state of a server.
type Status string

// Server states.
const (
	Pending Status = "pending"
	Online  Status = "online"
	Offline Status = "offline"
	Revoked Status = "revoked"
)

// Server is a managed server.
type Server struct {
	ID                      uuid.UUID
	Name                    string
	PublicIPv4              netip.Addr // zero when not set
	PublicIPv6              netip.Addr // zero when not set
	Status                  Status
	AgentVersion            string // empty before enrolment
	LastSeenAt              *time.Time
	RoutesGeneration        int64
	RoutesAppliedGeneration int64
	RoutesError             string
	CreatedBy               uuid.UUID
	CreatedAt               time.Time
}

// HostInfo is what the agent reports about its machine.
type HostInfo struct {
	Hostname      string `json:"hostname,omitempty"`
	OS            string `json:"os,omitempty"`
	Arch          string `json:"arch,omitempty"`
	Kernel        string `json:"kernel,omitempty"`
	DockerVersion string `json:"docker_version,omitempty"`
	CPUCount      uint32 `json:"cpu_count,omitempty"`
	ProtocolMajor uint32 `json:"protocol_major,omitempty"`
	ProtocolMinor uint32 `json:"protocol_minor,omitempty"`
}

// AgentInfo describes an agent.
type AgentInfo struct {
	Version string
	Host    HostInfo
}

// EnrollmentToken is a stored one time enrolment token.
type EnrollmentToken struct {
	ID        uuid.UUID
	ServerID  uuid.UUID
	Hash      []byte
	ExpiresAt time.Time
	CreatedBy uuid.UUID
}

// Certificate is an issued agent certificate.
type Certificate struct {
	Serial          string
	ServerID        uuid.UUID
	PublicKeySHA256 []byte
	NotAfter        time.Time
}

// CertificateStatus is what an agent connection is checked against.
type CertificateStatus struct {
	ServerID      uuid.UUID
	Revoked       bool
	ServerStatus  Status
	ServerDeleted bool
}

// Enrollment consumes a token and installs a new identity.
type Enrollment struct {
	TokenHash   []byte
	Now         time.Time
	Certificate Certificate
	Agent       AgentInfo
}

// Expiring is a server whose certificate is close to expiry.
type Expiring struct {
	ServerID uuid.UUID
	NotAfter time.Time
}

// ListFilter selects a page of servers, newest first.
type ListFilter struct {
	// Member restricts to servers granted to projects of this user, unless nil.
	Member uuid.UUID
	// Before returns servers older than this ID, unless nil.
	Before uuid.UUID
	Limit  int
}

// Errors returned by a Store.
var (
	ErrNotFound     = errors.New("server not found")
	ErrNameTaken    = errors.New("server name is taken")
	ErrInUse        = errors.New("server is in use")
	ErrInvalidToken = errors.New("enrolment token is unknown, used or expired")
	ErrRevoked      = errors.New("server identity is revoked")
)

// ErrSilent is the reason given when a silent agent stream is closed.
var ErrSilent = errors.New("agent was silent for too long")

// Store persists servers. Methods that take audit events write them in the same
// transaction as the change.
type Store interface {
	List(ctx context.Context, filter ListFilter) ([]Server, error)
	Get(ctx context.Context, id uuid.UUID) (Server, error)
	// Granted reports whether a project of the user may deploy to the server.
	Granted(ctx context.Context, serverID, userID uuid.UUID) (bool, error)
	// CountByStatus counts all servers, or those granted to member unless nil.
	CountByStatus(ctx context.Context, member uuid.UUID) (map[Status]int, error)

	Create(ctx context.Context, server Server, token EnrollmentToken, event audit.Event) (Server, error)
	// Update locks the server, lets apply change its name and addresses and
	// stores the result. An error from apply changes nothing.
	Update(ctx context.Context, id uuid.UUID, apply func(*Server) (audit.Event, error)) (Server, error)
	// Delete removes a server without applications, with its identity and
	// grants. It returns ErrInUse otherwise.
	Delete(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) error
	// Revoke rejects every certificate and unused token of the server.
	Revoke(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) (Server, error)
	// ReplaceEnrollmentToken stores a token and removes unused earlier ones.
	ReplaceEnrollmentToken(ctx context.Context, token EnrollmentToken, event audit.Event) error

	// FindEnrollmentToken returns the server of a usable token.
	FindEnrollmentToken(ctx context.Context, hash []byte, now time.Time) (uuid.UUID, error)
	// Enroll consumes the token and records the certificate, revoking earlier
	// ones. Concurrent calls with one token succeed exactly once.
	Enroll(ctx context.Context, enrollment Enrollment, event audit.Event) error
	CertificateStatus(ctx context.Context, serial string) (CertificateStatus, error)
	// AddCertificate records a renewal. It returns ErrRevoked for a revoked or
	// removed server.
	AddCertificate(ctx context.Context, certificate Certificate, event audit.Event) error
	// Connected marks the server online. It returns ErrRevoked for a revoked or
	// removed server, as does Heartbeat.
	Connected(ctx context.Context, id uuid.UUID, agent AgentInfo, appliedGeneration int64, now time.Time) error
	Heartbeat(ctx context.Context, id uuid.UUID, now time.Time) error
	RoutesApplied(ctx context.Context, id uuid.UUID, generation int64, problem string) error
	// MarkSilentOffline marks online servers not heard from since cutoff.
	MarkSilentOffline(ctx context.Context, cutoff time.Time) ([]uuid.UUID, error)
	Expiring(ctx context.Context, before time.Time) ([]Expiring, error)
	// HasLiveCertificates reports whether any agent holds a usable certificate.
	HasLiveCertificates(ctx context.Context, now time.Time) (bool, error)
	PurgeEnrollmentTokens(ctx context.Context, before time.Time) error
}
