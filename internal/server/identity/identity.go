// Package identity owns users, sessions, password hashing and the bootstrap of
// the first administrator. See docs/04-api/authentication.md.
package identity

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
)

// Session and token lifetimes.
const (
	SessionIdleTimeout     = 7 * 24 * time.Hour
	SessionLifetime        = 30 * 24 * time.Hour
	BootstrapTokenLifetime = 30 * time.Minute
	// expiredRetention keeps expired sessions and tokens for a while.
	expiredRetention = 7 * 24 * time.Hour
	// touchInterval limits how often a session records its use.
	touchInterval = time.Minute
	// idempotencyRetention applies to deployment requests.
	idempotencyRetention = 24 * time.Hour
	maxUserAgentLength   = 512
)

// User is an account without its password hash.
type User struct {
	ID           uuid.UUID
	Email        string
	DisplayName  string
	InstanceRole authz.InstanceRole
	Disabled     bool
}

// Credentials are a user with the stored password hash.
type Credentials struct {
	User
	PasswordHash string
}

// Session is a signed in browser.
type Session struct {
	ID         uuid.UUID
	User       User
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
}

// Principal is what authorisation checks use.
func (s Session) Principal() authz.Principal {
	return authz.Principal{UserID: s.User.ID, InstanceRole: s.User.InstanceRole}
}

// NewUser is a user to create.
type NewUser struct {
	ID           uuid.UUID
	Email        string
	DisplayName  string
	PasswordHash string
	InstanceRole authz.InstanceRole
}

// NewSession is a session to create. Only the hash of its token is stored.
type NewSession struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	TokenHash []byte
	IP        netip.Addr
	UserAgent string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Errors returned by a Store.
var (
	ErrNoUser              = errors.New("user not found")
	ErrNoSession           = errors.New("session not found")
	ErrInvalidToken        = errors.New("token is unknown, used or expired")
	ErrAlreadyBootstrapped = errors.New("an administrator already exists")
)

// Store persists identity data. Methods that take audit events write them in
// the same transaction as the change.
type Store interface {
	CountUsers(ctx context.Context) (int64, error)
	UserByEmail(ctx context.Context, email string) (Credentials, error)
	UpdatePasswordHash(ctx context.Context, userID uuid.UUID, hash string) error

	// CreateBootstrapToken replaces unused bootstrap tokens. It returns
	// ErrAlreadyBootstrapped when any user exists.
	CreateBootstrapToken(ctx context.Context, id uuid.UUID, tokenHash []byte, expiresAt time.Time, event audit.Event) error
	// Bootstrap consumes the token and creates the first user and session, all
	// or nothing. Concurrent calls succeed at most once.
	Bootstrap(ctx context.Context, tokenHash []byte, now time.Time, user NewUser, session NewSession, events ...audit.Event) error

	// CreateSession stores a session and removes the one identified by replaces,
	// if any.
	CreateSession(ctx context.Context, session NewSession, replaces []byte, event audit.Event) error
	SessionByTokenHash(ctx context.Context, tokenHash []byte) (Session, error)
	TouchSession(ctx context.Context, id uuid.UUID, now time.Time) error
	DeleteSession(ctx context.Context, id uuid.UUID, event audit.Event) error

	// Purge removes sessions and tokens that expired before expiredBefore,
	// sessions idle since before idleBefore and idempotency keys older than
	// keysBefore.
	Purge(ctx context.Context, expiredBefore, idleBefore, keysBefore time.Time) error
}
