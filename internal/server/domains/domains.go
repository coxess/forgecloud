// Package domains manages the host names of applications and checks their DNS
// records. The states are in docs/02-architecture/routing-engine.md.
package domains

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
)

// Status is the state of a domain.
type Status string

// Domain states.
const (
	PendingDNS   Status = "pending_dns"
	Provisioning Status = "provisioning"
	Active       Status = "active"
	Error        Status = "error"
)

// Domain is a host name with the facts about where it is served.
type Domain struct {
	ID            uuid.UUID
	ApplicationID uuid.UUID
	Hostname      string
	Status        Status
	LastError     *string
	// CheckedAt is the last DNS check. While provisioning it is when that
	// state began.
	CheckedAt *time.Time
	CreatedAt time.Time

	Target
}

// Target is where the domain of an application must point.
type Target struct {
	ProjectID  uuid.UUID
	ServerID   uuid.UUID
	PublicIPv4 netip.Addr
	PublicIPv6 netip.Addr
}

// Route is one entry of a route snapshot.
type Route struct {
	Hostname      string
	ApplicationID uuid.UUID
}

// Store errors.
var (
	ErrNotFound  = errors.New("domains: not found")
	ErrNameTaken = errors.New("domains: hostname taken")
)

// Store persists domains. A change that alters the route snapshot increments
// the routes generation of the server in the same transaction.
type Store interface {
	// DomainTarget returns where the domains of a live application point.
	DomainTarget(ctx context.Context, applicationID uuid.UUID) (Target, error)
	ListDomains(ctx context.Context, applicationID uuid.UUID) ([]Domain, error)
	GetDomain(ctx context.Context, id uuid.UUID) (Domain, error)
	CreateDomain(ctx context.Context, d Domain, event audit.Event) error
	// UpdateDomain saves the state apply leaves on the locked domain.
	UpdateDomain(ctx context.Context, id uuid.UUID, apply func(*Domain)) (Domain, error)
	DeleteDomain(ctx context.Context, id uuid.UUID, event audit.Event) error
	// ServerDomains returns the domains of all applications on a server.
	ServerDomains(ctx context.Context, serverID uuid.UUID) ([]Domain, error)
	// PendingDomains returns domains waiting for DNS, least recently checked
	// first.
	PendingDomains(ctx context.Context, limit int) ([]Domain, error)
}
