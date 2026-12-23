package identity

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
)

const (
	purposeBootstrap = "bootstrap"
)

// DB is what the store needs from a connection pool.
type DB interface {
	dbgen.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SQLStore implements Store with PostgreSQL.
type SQLStore struct{ db DB }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db DB) *SQLStore { return &SQLStore{db: db} }

// CountUsers implements Store.
func (s *SQLStore) CountUsers(ctx context.Context) (int64, error) {
	return dbgen.New(s.db).CountUsers(ctx)
}

// UserByEmail implements Store.
func (s *SQLStore) UserByEmail(ctx context.Context, email string) (Credentials, error) {
	row, err := dbgen.New(s.db).GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return Credentials{}, ErrNoUser
	}
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{
		User: User{
			ID:           row.ID,
			Email:        row.Email,
			DisplayName:  row.DisplayName,
			InstanceRole: authz.InstanceRole(row.InstanceRole),
			Disabled:     row.DisabledAt != nil,
		},
		PasswordHash: row.PasswordHash,
	}, nil
}

// UpdatePasswordHash implements Store.
func (s *SQLStore) UpdatePasswordHash(ctx context.Context, userID uuid.UUID, hash string) error {
	return dbgen.New(s.db).UpdatePasswordHash(ctx, dbgen.UpdatePasswordHashParams{ID: userID, PasswordHash: hash})
}

// CreateBootstrapToken implements Store.
func (s *SQLStore) CreateBootstrapToken(ctx context.Context, id uuid.UUID, tokenHash []byte, expiresAt time.Time, event audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := requireNoUsers(ctx, q); err != nil {
			return err
		}
		if err := q.DeleteUnusedUserTokens(ctx, purposeBootstrap); err != nil {
			return fmt.Errorf("remove old tokens: %w", err)
		}
		role := string(authz.Admin)
		err := q.InsertUserToken(ctx, dbgen.InsertUserTokenParams{
			ID:           id,
			Purpose:      purposeBootstrap,
			TokenHash:    tokenHash,
			InstanceRole: &role,
			ExpiresAt:    expiresAt,
		})
		if err != nil {
			return fmt.Errorf("insert token: %w", err)
		}
		return audit.Insert(ctx, tx, event)
	})
}

// Bootstrap implements Store.
func (s *SQLStore) Bootstrap(ctx context.Context, tokenHash []byte, now time.Time, user NewUser, session NewSession, events ...audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := requireNoUsers(ctx, q); err != nil {
			return err
		}
		_, err := q.ConsumeUserToken(ctx, dbgen.ConsumeUserTokenParams{Now: now, TokenHash: tokenHash, Purpose: purposeBootstrap})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return fmt.Errorf("consume token: %w", err)
		}
		_, err = q.InsertUser(ctx, dbgen.InsertUserParams{
			ID:           user.ID,
			Email:        user.Email,
			DisplayName:  user.DisplayName,
			PasswordHash: user.PasswordHash,
			InstanceRole: string(user.InstanceRole),
		})
		if err != nil {
			return fmt.Errorf("insert user: %w", err)
		}
		if err := q.DeleteUnusedUserTokens(ctx, purposeBootstrap); err != nil {
			return fmt.Errorf("remove other tokens: %w", err)
		}
		if err := insertSession(ctx, q, session); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, events...)
	})
}

// requireNoUsers takes the bootstrap lock first, so that the count stays true
// until the transaction ends.
func requireNoUsers(ctx context.Context, q *dbgen.Queries) error {
	if err := q.LockBootstrap(ctx); err != nil {
		return fmt.Errorf("lock bootstrap: %w", err)
	}
	count, err := q.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if count > 0 {
		return ErrAlreadyBootstrapped
	}
	return nil
}

// CreateSession implements Store.
func (s *SQLStore) CreateSession(ctx context.Context, session NewSession, replaces []byte, event audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if len(replaces) > 0 {
			if _, err := q.DeleteSessionByTokenHash(ctx, replaces); err != nil {
				return fmt.Errorf("remove previous session: %w", err)
			}
		}
		if err := insertSession(ctx, q, session); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

func insertSession(ctx context.Context, q *dbgen.Queries, session NewSession) error {
	var ip *netip.Addr
	if session.IP.IsValid() {
		addr := session.IP.WithZone("")
		ip = &addr
	}
	var userAgent *string
	if session.UserAgent != "" {
		userAgent = &session.UserAgent
	}
	err := q.InsertSession(ctx, dbgen.InsertSessionParams{
		ID:         session.ID,
		UserID:     session.UserID,
		TokenHash:  session.TokenHash,
		Ip:         ip,
		UserAgent:  userAgent,
		CreatedAt:  session.CreatedAt,
		LastSeenAt: session.CreatedAt,
		ExpiresAt:  session.ExpiresAt,
	})
	if err != nil {
		return fmt.Errorf("insert session: %w", err)
	}
	return nil
}

// SessionByTokenHash implements Store.
func (s *SQLStore) SessionByTokenHash(ctx context.Context, tokenHash []byte) (Session, error) {
	row, err := dbgen.New(s.db).GetSessionByTokenHash(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, err
	}
	return Session{
		ID: row.SessionID,
		User: User{
			ID:           row.UserID,
			Email:        row.Email,
			DisplayName:  row.DisplayName,
			InstanceRole: authz.InstanceRole(row.InstanceRole),
			Disabled:     row.DisabledAt != nil,
		},
		CreatedAt:  row.CreatedAt,
		LastSeenAt: row.LastSeenAt,
		ExpiresAt:  row.ExpiresAt,
	}, nil
}

// TouchSession implements Store.
func (s *SQLStore) TouchSession(ctx context.Context, id uuid.UUID, now time.Time) error {
	return dbgen.New(s.db).TouchSession(ctx, dbgen.TouchSessionParams{ID: id, Now: now})
}

// DeleteSession implements Store.
func (s *SQLStore) DeleteSession(ctx context.Context, id uuid.UUID, event audit.Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := dbgen.New(tx).DeleteSession(ctx, id); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

// Purge implements Store.
func (s *SQLStore) Purge(ctx context.Context, expiredBefore, idleBefore, keysBefore time.Time) error {
	q := dbgen.New(s.db)
	_, err := q.DeleteExpiredSessions(ctx, dbgen.DeleteExpiredSessionsParams{ExpiredBefore: expiredBefore, IdleBefore: idleBefore})
	if err != nil {
		return fmt.Errorf("delete sessions: %w", err)
	}
	if _, err := q.DeleteExpiredUserTokens(ctx, expiredBefore); err != nil {
		return fmt.Errorf("delete user tokens: %w", err)
	}
	if _, err := q.DeleteExpiredIdempotencyKeys(ctx, keysBefore); err != nil {
		return fmt.Errorf("delete idempotency keys: %w", err)
	}
	return nil
}
