package domains

import (
	"context"
	"errors"
	"net/netip"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/database"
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

func (s *SQLStore) tx(ctx context.Context, fn func(tx pgx.Tx, q *dbgen.Queries) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return fn(tx, dbgen.New(tx)) })
}

// DomainTarget implements Store.
func (s *SQLStore) DomainTarget(ctx context.Context, applicationID uuid.UUID) (Target, error) {
	q := dbgen.New(s.db)
	a, err := q.GetApplication(ctx, applicationID)
	if err != nil {
		return Target{}, notFound(err)
	}
	server, err := q.GetServer(ctx, a.Application.ServerID)
	if err != nil {
		return Target{}, notFound(err)
	}
	return Target{ProjectID: a.Application.ProjectID, ServerID: server.ID, PublicIPv4: addr(server.PublicIpv4), PublicIPv6: addr(server.PublicIpv6)}, nil
}

// ListDomains implements Store.
func (s *SQLStore) ListDomains(ctx context.Context, applicationID uuid.UUID) ([]Domain, error) {
	rows, err := dbgen.New(s.db).ListDomains(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	list := make([]Domain, len(rows))
	for i, r := range rows {
		list[i] = fromRow(dbgen.GetDomainRow(r))
	}
	return list, nil
}

// GetDomain implements Store.
func (s *SQLStore) GetDomain(ctx context.Context, id uuid.UUID) (Domain, error) {
	r, err := dbgen.New(s.db).GetDomain(ctx, id)
	if err != nil {
		return Domain{}, notFound(err)
	}
	return fromRow(r), nil
}

// CreateDomain implements Store.
func (s *SQLStore) CreateDomain(ctx context.Context, d Domain, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.LockDomainApplication(ctx, d.ApplicationID); err != nil {
			return notFound(err)
		}
		err := q.InsertDomain(ctx, dbgen.InsertDomainParams{ID: d.ID, ApplicationID: d.ApplicationID, Hostname: d.Hostname, CreatedAt: d.CreatedAt})
		if database.IsUniqueViolation(err, "domains_hostname_key") {
			return ErrNameTaken
		}
		if err != nil {
			return err
		}
		return audit.Insert(ctx, tx, event)
	})
}

// UpdateDomain implements Store.
func (s *SQLStore) UpdateDomain(ctx context.Context, id uuid.UUID, apply func(*Domain)) (Domain, error) {
	var updated Domain
	err := s.tx(ctx, func(_ pgx.Tx, q *dbgen.Queries) error {
		if _, err := q.LockDomain(ctx, id); err != nil {
			return notFound(err)
		}
		r, err := q.GetDomain(ctx, id)
		if err != nil {
			return notFound(err)
		}
		updated = fromRow(r)
		before := updated.Status
		apply(&updated)
		err = q.UpdateDomain(ctx, dbgen.UpdateDomainParams{ID: id, Status: string(updated.Status), LastError: updated.LastError, CheckedAt: updated.CheckedAt})
		if err != nil {
			return err
		}
		if (before == PendingDNS) != (updated.Status == PendingDNS) {
			return q.BumpRoutesGeneration(ctx, updated.ServerID)
		}
		return nil
	})
	return updated, err
}

// DeleteDomain implements Store.
func (s *SQLStore) DeleteDomain(ctx context.Context, id uuid.UUID, event audit.Event) error {
	return s.tx(ctx, func(tx pgx.Tx, q *dbgen.Queries) error {
		row, err := q.LockDomain(ctx, id)
		if err != nil {
			return notFound(err)
		}
		r, err := q.GetDomain(ctx, id)
		if err != nil {
			return notFound(err)
		}
		if err := q.DeleteDomain(ctx, id); err != nil {
			return err
		}
		if Status(row.Status) != PendingDNS {
			if err := q.BumpRoutesGeneration(ctx, r.ServerID); err != nil {
				return err
			}
		}
		return audit.Insert(ctx, tx, event)
	})
}

// ServerDomains implements Store.
func (s *SQLStore) ServerDomains(ctx context.Context, serverID uuid.UUID) ([]Domain, error) {
	rows, err := dbgen.New(s.db).ListServerDomains(ctx, serverID)
	if err != nil {
		return nil, err
	}
	list := make([]Domain, len(rows))
	for i, r := range rows {
		list[i] = fromRow(dbgen.GetDomainRow(r))
	}
	return list, nil
}

// PendingDomains implements Store.
func (s *SQLStore) PendingDomains(ctx context.Context, limit int) ([]Domain, error) {
	rows, err := dbgen.New(s.db).ListPendingDomains(ctx, int32(limit))
	if err != nil {
		return nil, err
	}
	list := make([]Domain, len(rows))
	for i, r := range rows {
		list[i] = fromRow(dbgen.GetDomainRow(r))
	}
	return list, nil
}

func fromRow(r dbgen.GetDomainRow) Domain {
	d := r.Domain
	return Domain{
		ID: d.ID, ApplicationID: d.ApplicationID, Hostname: d.Hostname, Status: Status(d.Status),
		LastError: d.LastError, CheckedAt: d.CheckedAt, CreatedAt: d.CreatedAt,
		Target: Target{ProjectID: r.ProjectID, ServerID: r.ServerID, PublicIPv4: addr(r.PublicIpv4), PublicIPv6: addr(r.PublicIpv6)},
	}
}

func addr(a *netip.Addr) netip.Addr {
	if a == nil {
		return netip.Addr{}
	}
	return *a
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
