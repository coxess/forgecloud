package servertest

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/identity"
)

type session struct {
	identity.NewSession
	lastSeen time.Time
}

type userToken struct {
	hash    []byte
	expires time.Time
	used    bool
}

// Identity is an in-memory identity.Store.
type Identity struct {
	mu       sync.Mutex
	audit    *AuditLog
	users    map[uuid.UUID]identity.Credentials
	sessions map[uuid.UUID]*session
	tokens   []*userToken
	err      error
}

var _ identity.Store = (*Identity)(nil)

// NewIdentity returns an empty store writing audit events to log.
func NewIdentity(log *AuditLog) *Identity {
	return &Identity{audit: log, users: map[uuid.UUID]identity.Credentials{}, sessions: map[uuid.UUID]*session{}}
}

// Fail makes every later call fail, like a lost database connection.
func (s *Identity) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// AddUser inserts an account directly.
func (s *Identity) AddUser(c identity.Credentials) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[c.ID] = c
}

// User returns the stored account.
func (s *Identity) User(id uuid.UUID) identity.Credentials {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.users[id]
}

// SetDisabled disables or enables an account.
func (s *Identity) SetDisabled(id uuid.UUID, disabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.users[id]
	c.Disabled = disabled
	s.users[id] = c
}

// SessionCount is the number of stored sessions.
func (s *Identity) SessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// CountUsers implements identity.Store.
func (s *Identity) CountUsers(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.users)), s.err
}

// UserByEmail implements identity.Store.
func (s *Identity) UserByEmail(_ context.Context, email string) (identity.Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return identity.Credentials{}, s.err
	}
	for _, c := range s.users {
		if strings.EqualFold(c.Email, email) {
			return c, nil
		}
	}
	return identity.Credentials{}, identity.ErrNoUser
}

// UpdatePasswordHash implements identity.Store.
func (s *Identity) UpdatePasswordHash(_ context.Context, userID uuid.UUID, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	c := s.users[userID]
	c.PasswordHash = hash
	s.users[userID] = c
	return nil
}

// CreateBootstrapToken implements identity.Store.
func (s *Identity) CreateBootstrapToken(_ context.Context, _ uuid.UUID, tokenHash []byte, expiresAt time.Time, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if len(s.users) > 0 {
		return identity.ErrAlreadyBootstrapped
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	s.tokens = []*userToken{{hash: tokenHash, expires: expiresAt}}
	return nil
}

// Bootstrap implements identity.Store.
func (s *Identity) Bootstrap(_ context.Context, tokenHash []byte, now time.Time, user identity.NewUser, ns identity.NewSession, events ...audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if len(s.users) > 0 {
		return identity.ErrAlreadyBootstrapped
	}
	for _, t := range s.tokens {
		if bytes.Equal(t.hash, tokenHash) && !t.used && t.expires.After(now) {
			if err := s.audit.add(events...); err != nil {
				return err
			}
			t.used = true
			s.users[user.ID] = identity.Credentials{
				User:         identity.User{ID: user.ID, Email: user.Email, DisplayName: user.DisplayName, InstanceRole: user.InstanceRole},
				PasswordHash: user.PasswordHash,
			}
			s.sessions[ns.ID] = &session{NewSession: ns, lastSeen: ns.CreatedAt}
			return nil
		}
	}
	return identity.ErrInvalidToken
}

// CreateSession implements identity.Store.
func (s *Identity) CreateSession(_ context.Context, ns identity.NewSession, replaces []byte, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	for id, existing := range s.sessions {
		if len(replaces) > 0 && bytes.Equal(existing.TokenHash, replaces) {
			delete(s.sessions, id)
		}
	}
	s.sessions[ns.ID] = &session{NewSession: ns, lastSeen: ns.CreatedAt}
	return nil
}

// SessionByTokenHash implements identity.Store.
func (s *Identity) SessionByTokenHash(_ context.Context, tokenHash []byte) (identity.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return identity.Session{}, s.err
	}
	for _, existing := range s.sessions {
		if bytes.Equal(existing.TokenHash, tokenHash) {
			return identity.Session{
				ID:         existing.ID,
				User:       s.users[existing.UserID].User,
				CreatedAt:  existing.CreatedAt,
				LastSeenAt: existing.lastSeen,
				ExpiresAt:  existing.ExpiresAt,
			}, nil
		}
	}
	return identity.Session{}, identity.ErrNoSession
}

// TouchSession implements identity.Store.
func (s *Identity) TouchSession(_ context.Context, id uuid.UUID, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.sessions[id]; ok && s.err == nil {
		existing.lastSeen = now
	}
	return s.err
}

// DeleteSession implements identity.Store.
func (s *Identity) DeleteSession(_ context.Context, id uuid.UUID, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if err := s.audit.add(event); err != nil {
		return err
	}
	delete(s.sessions, id)
	return nil
}

// Purge implements identity.Store.
func (s *Identity) Purge(_ context.Context, expiredBefore, idleBefore, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, existing := range s.sessions {
		if existing.ExpiresAt.Before(expiredBefore) || existing.lastSeen.Before(idleBefore) {
			delete(s.sessions, id)
		}
	}
	return s.err
}

// Credentials builds an account for AddUser. The hash comes from the caller's
// hasher.
func Credentials(email, name string, role authz.InstanceRole, hash string) identity.Credentials {
	return identity.Credentials{
		User:         identity.User{ID: uuid.Must(uuid.NewV7()), Email: email, DisplayName: name, InstanceRole: role},
		PasswordHash: hash,
	}
}
