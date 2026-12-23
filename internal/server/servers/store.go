package servers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database"
)

// nameIndex is the unique index on live server names.
const nameIndex = "servers_name_key"

// DB is what the store needs from a connection pool.
type DB interface {
	dbgen.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SQLStore implements Store with PostgreSQL. Transactions that change a
// server lock its row first, so that revocation, enrolment and renewal of one
// server happen one after the other.
type SQLStore struct{ db DB }

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a store using db.
func NewSQLStore(db DB) *SQLStore { return &SQLStore{db: db} }

func (s *SQLStore) tx(ctx context.Context, fn func(tx pgx.Tx, q *dbgen.Queries) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return fn(tx, dbgen.New(tx)) })
}

// List implements Store.
func (s *SQLStore) List(ctx context.Context, f ListFilter) ([]Server, error) {
	before := uuid.NullUUID{UUID: f.Before, Valid: f.Before != uuid.Nil}
	q := dbgen.New(s.db)
	var rows []dbgen.Server
	var err error
	if f.Member == uuid.Nil {
		rows, err = q.ListServers(ctx, dbgen.ListServersParams{BeforeID: before, MaxRows: int32(f.Limit)})
	} else {
		rows, err = q.ListServersForMember(ctx, dbgen.ListServersForMemberParams{BeforeID: before, UserID: f.Member, MaxRows: int32(f.Limit)})
	}
	if err != nil {
		return nil, err
	}
	servers := make([]Server, len(rows))
	for i, row := range rows {
		servers[i] = fromRow(row)
	}
	return servers, nil
}

// Get implements Store.
func (s *SQLStore) Get(ctx context.Context, id uuid.UUID) (Server, error) {
	row, err := dbgen.New(s.db).GetServer(ctx, id)
	if err != nil {
		return Server{}, notFound(err)
	}
	return fromRow(row), nil
}

// Granted implements Store.
func (s *SQLStore) Granted(ctx context.Context, serverID, userID uuid.UUID) (bool, error) {
	return dbgen.New(s.db).ServerGrantedToUser(ctx, dbgen.ServerGrantedToUserParams{ServerID: serverID, UserID: userID})
}

// CountByStatus implements Store.
func (s *SQLStore) CountByStatus(ctx context.Context, member uuid.UUID) (map[Status]int, error) {
	q := dbgen.New(s.db)
	counts := map[Status]int{}
	if member == uuid.Nil {
		rows, err := q.CountServersByStatus(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			counts[Status(r.Status)] = int(r.Total)
		}
		return counts, nil
	}
	rows, err := q.CountServersByStatusForMember(ctx, member)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		counts[Status(r.Status)] = int(r.Total)
	}
	return counts, nil
}

// Create implements Store.
func (s *SQLStore) Create(ctx context.Context, server Server, token EnrollmentToken, event audit.Event) (Server, error) {
	var created Server
	err := s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.InsertServer(ctx, dbgen.InsertServerParams{
			ID:         server.ID,
			Name:       server.Name,
			PublicIpv4: addrParam(server.PublicIPv4),
			PublicIpv6: addrParam(server.PublicIPv6),
			CreatedBy:  server.CreatedBy,
		})
		if database.IsUniqueViolation(err, nameIndex) {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert server: %w", err)
		}
		created = fromRow(row)
		if err := insertToken(ctx, q, token); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
	return created, err
}

// Update implements Store.
func (s *SQLStore) Update(ctx context.Context, id uuid.UUID, apply func(*Server) (audit.Event, error)) (Server, error) {
	var updated Server
	err := s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.GetServerForUpdate(ctx, id)
		if err != nil {
			return notFound(err)
		}
		server := fromRow(row)
		event, err := apply(&server)
		if err != nil {
			return err
		}
		row, err = q.UpdateServer(ctx, dbgen.UpdateServerParams{
			ID:         id,
			Name:       server.Name,
			PublicIpv4: addrParam(server.PublicIPv4),
			PublicIpv6: addrParam(server.PublicIPv6),
		})
		if database.IsUniqueViolation(err, nameIndex) {
			return ErrNameTaken
		}
		if err != nil {
			return fmt.Errorf("update server: %w", err)
		}
		updated = fromRow(row)
		return audit.Insert(ctx, tx, event)
	})
	return updated, err
}

// Delete implements Store.
func (s *SQLStore) Delete(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.GetServerForUpdate(ctx, id); err != nil {
			return notFound(err)
		}
		applications, err := q.CountApplicationsOnServer(ctx, id)
		if err != nil {
			return fmt.Errorf("count applications: %w", err)
		}
		if applications > 0 {
			return ErrInUse
		}
		if _, err := q.SoftDeleteServer(ctx, dbgen.SoftDeleteServerParams{ID: id, Now: now}); err != nil {
			return fmt.Errorf("delete server: %w", err)
		}
		if err := dropIdentity(ctx, q, id, now); err != nil {
			return err
		}
		if err := q.RevokeServerGrants(ctx, dbgen.RevokeServerGrantsParams{ServerID: id, Now: now}); err != nil {
			return fmt.Errorf("withdraw grants: %w", err)
		}
		return audit.Insert(ctx, tx, event)
	})
}

// Revoke implements Store.
func (s *SQLStore) Revoke(ctx context.Context, id uuid.UUID, now time.Time, event audit.Event) (Server, error) {
	var revoked Server
	err := s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.SetServerRevoked(ctx, id)
		if err != nil {
			return notFound(err)
		}
		revoked = fromRow(row)
		if err := dropIdentity(ctx, q, id, now); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
	return revoked, err
}

// dropIdentity revokes all certificates and unused enrolment tokens.
func dropIdentity(ctx context.Context, q *dbgen.Queries, id uuid.UUID, now time.Time) error {
	if err := q.RevokeServerCertificates(ctx, dbgen.RevokeServerCertificatesParams{ServerID: id, Now: now}); err != nil {
		return fmt.Errorf("revoke certificates: %w", err)
	}
	if err := q.DeleteUnusedEnrollmentTokens(ctx, id); err != nil {
		return fmt.Errorf("remove enrolment tokens: %w", err)
	}
	return nil
}

// ReplaceEnrollmentToken implements Store.
func (s *SQLStore) ReplaceEnrollmentToken(ctx context.Context, token EnrollmentToken, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.GetServerForUpdate(ctx, token.ServerID); err != nil {
			return notFound(err)
		}
		if err := q.DeleteUnusedEnrollmentTokens(ctx, token.ServerID); err != nil {
			return fmt.Errorf("remove enrolment tokens: %w", err)
		}
		if err := insertToken(ctx, q, token); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

func insertToken(ctx context.Context, q *dbgen.Queries, token EnrollmentToken) error {
	err := q.InsertEnrollmentToken(ctx, dbgen.InsertEnrollmentTokenParams{
		ID:        token.ID,
		ServerID:  token.ServerID,
		TokenHash: token.Hash,
		ExpiresAt: token.ExpiresAt,
		CreatedBy: token.CreatedBy,
	})
	if err != nil {
		return fmt.Errorf("insert enrolment token: %w", err)
	}
	return nil
}

// FindEnrollmentToken implements Store.
func (s *SQLStore) FindEnrollmentToken(ctx context.Context, hash []byte, now time.Time) (uuid.UUID, error) {
	id, err := dbgen.New(s.db).FindEnrollmentToken(ctx, dbgen.FindEnrollmentTokenParams{TokenHash: hash, Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrInvalidToken
	}
	return id, err
}

// Enroll implements Store.
func (s *SQLStore) Enroll(ctx context.Context, e Enrollment, event audit.Event) error {
	info, err := json.Marshal(e.Agent.Host)
	if err != nil {
		return fmt.Errorf("encode host information: %w", err)
	}
	id := e.Certificate.ServerID
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.GetServerForUpdate(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalidToken
			}
			return err
		}
		consumed, err := q.ConsumeEnrollmentToken(ctx, dbgen.ConsumeEnrollmentTokenParams{TokenHash: e.TokenHash, Now: e.Now})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return fmt.Errorf("consume enrolment token: %w", err)
		}
		if consumed != id {
			return ErrInvalidToken
		}
		if err := q.RevokeServerCertificates(ctx, dbgen.RevokeServerCertificatesParams{ServerID: id, Now: e.Now}); err != nil {
			return fmt.Errorf("revoke earlier certificates: %w", err)
		}
		if err := insertCertificate(ctx, q, e.Certificate); err != nil {
			return err
		}
		rows, err := q.EnrollServer(ctx, dbgen.EnrollServerParams{ID: id, AgentVersion: &e.Agent.Version, HostInfo: info})
		if err != nil {
			return fmt.Errorf("update server: %w", err)
		}
		if rows == 0 {
			return ErrInvalidToken
		}
		return audit.Insert(ctx, tx, event)
	})
}

func insertCertificate(ctx context.Context, q *dbgen.Queries, c Certificate) error {
	err := q.InsertAgentCertificate(ctx, dbgen.InsertAgentCertificateParams{
		Serial:          c.Serial,
		ServerID:        c.ServerID,
		PublicKeySha256: c.PublicKeySHA256,
		NotAfter:        c.NotAfter,
	})
	if err != nil {
		return fmt.Errorf("insert certificate: %w", err)
	}
	return nil
}

// CertificateStatus implements Store.
func (s *SQLStore) CertificateStatus(ctx context.Context, serial string) (CertificateStatus, error) {
	row, err := dbgen.New(s.db).GetAgentCertificate(ctx, serial)
	if err != nil {
		return CertificateStatus{}, notFound(err)
	}
	return CertificateStatus{
		ServerID:      row.ServerID,
		Revoked:       row.RevokedAt != nil,
		ServerStatus:  Status(row.ServerStatus),
		ServerDeleted: row.ServerDeletedAt != nil,
	}, nil
}

// AddCertificate implements Store.
func (s *SQLStore) AddCertificate(ctx context.Context, c Certificate, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.GetServerForUpdate(ctx, c.ServerID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && Status(row.Status) == Revoked) {
			return ErrRevoked
		}
		if err != nil {
			return err
		}
		if err := insertCertificate(ctx, q, c); err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

// Connected implements Store.
func (s *SQLStore) Connected(ctx context.Context, id uuid.UUID, agent AgentInfo, appliedGeneration int64, now time.Time) error {
	info, err := json.Marshal(agent.Host)
	if err != nil {
		return fmt.Errorf("encode host information: %w", err)
	}
	rows, err := dbgen.New(s.db).MarkServerConnected(ctx, dbgen.MarkServerConnectedParams{
		ID:                id,
		AgentVersion:      &agent.Version,
		HostInfo:          info,
		Now:               now,
		AppliedGeneration: appliedGeneration,
	})
	return alive(rows, err)
}

// Heartbeat implements Store.
func (s *SQLStore) Heartbeat(ctx context.Context, id uuid.UUID, now time.Time) error {
	rows, err := dbgen.New(s.db).RecordServerHeartbeat(ctx, dbgen.RecordServerHeartbeatParams{ID: id, Now: now})
	return alive(rows, err)
}

func alive(rows int64, err error) error {
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrRevoked
	}
	return nil
}

// RoutesApplied implements Store.
func (s *SQLStore) RoutesApplied(ctx context.Context, id uuid.UUID, generation int64, problem string) error {
	var routesError *string
	if problem != "" {
		routesError = &problem
	}
	return dbgen.New(s.db).SetRoutesApplied(ctx, dbgen.SetRoutesAppliedParams{ID: id, Generation: generation, RoutesError: routesError})
}

// MarkSilentOffline implements Store.
func (s *SQLStore) MarkSilentOffline(ctx context.Context, cutoff time.Time) ([]uuid.UUID, error) {
	return dbgen.New(s.db).MarkSilentServersOffline(ctx, cutoff)
}

// Expiring implements Store.
func (s *SQLStore) Expiring(ctx context.Context, before time.Time) ([]Expiring, error) {
	rows, err := dbgen.New(s.db).ListExpiringServers(ctx, before)
	if err != nil {
		return nil, err
	}
	expiring := make([]Expiring, len(rows))
	for i, r := range rows {
		expiring[i] = Expiring{ServerID: r.ServerID, NotAfter: r.NotAfter}
	}
	return expiring, nil
}

// HasLiveCertificates implements Store.
func (s *SQLStore) HasLiveCertificates(ctx context.Context, now time.Time) (bool, error) {
	return dbgen.New(s.db).HasLiveAgentCertificates(ctx, now)
}

// PurgeEnrollmentTokens implements Store.
func (s *SQLStore) PurgeEnrollmentTokens(ctx context.Context, before time.Time) error {
	_, err := dbgen.New(s.db).DeleteExpiredEnrollmentTokens(ctx, before)
	return err
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func addrParam(a netip.Addr) *netip.Addr {
	if !a.IsValid() {
		return nil
	}
	return &a
}

func fromRow(r dbgen.Server) Server {
	server := Server{
		ID:                      r.ID,
		Name:                    r.Name,
		Status:                  Status(r.Status),
		LastSeenAt:              r.LastSeenAt,
		RoutesGeneration:        r.RoutesGeneration,
		RoutesAppliedGeneration: r.RoutesAppliedGeneration,
		CreatedBy:               r.CreatedBy,
		CreatedAt:               r.CreatedAt,
	}
	if r.PublicIpv4 != nil {
		server.PublicIPv4 = *r.PublicIpv4
	}
	if r.PublicIpv6 != nil {
		server.PublicIPv6 = *r.PublicIpv6
	}
	if r.AgentVersion != nil {
		server.AgentVersion = *r.AgentVersion
	}
	if r.RoutesError != nil {
		server.RoutesError = *r.RoutesError
	}
	return server
}
