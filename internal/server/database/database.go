// Package database opens the PostgreSQL pool, runs migrations and holds the
// lock that keeps a second Control Plane process from starting.
package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/coxess/forgecloud/db/migrations"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

const (
	connectTimeout = 5 * time.Second
	maxConnections = 16
)

// Open returns a connection pool for the connection string dsn. It does not
// wait for the database to be reachable.
func Open(ctx context.Context, dsn secret.String) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn.Expose())
	if err != nil {
		// The parse error can quote the connection string, which holds a password.
		return nil, errors.New("invalid database connection string")
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	if cfg.MaxConns < maxConnections {
		cfg.MaxConns = maxConnections
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "forgecloud-server"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}
	return pool, nil
}

// Migrate applies all pending migrations. A PostgreSQL session lock keeps two
// runs from overlapping. It returns how many migrations were applied.
func Migrate(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return 0, fmt.Errorf("create migration lock: %w", err)
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
	if err != nil {
		return 0, fmt.Errorf("load migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return len(results), fmt.Errorf("apply migrations: %w", err)
	}
	return len(results), nil
}

// Schema compares the version of the database with the one this binary expects.
type Schema struct {
	provider *goose.Provider
	expected int64
}

// NewSchema prepares a version check against pool.
func NewSchema(pool *pgxpool.Pool) (*Schema, error) {
	provider, err := goose.NewProvider(goose.DialectPostgres, stdlib.OpenDBFromPool(pool), migrations.FS)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}
	sources := provider.ListSources()
	return &Schema{provider: provider, expected: sources[len(sources)-1].Version}, nil
}

// Expected is the version of the newest embedded migration.
func (s *Schema) Expected() int64 { return s.expected }

// Check returns an error unless the database is reachable and at the expected
// version.
func (s *Schema) Check(ctx context.Context) error {
	current, err := s.provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if current != s.expected {
		return fmt.Errorf("database schema is at version %d, this build needs %d: run `forgecloud-server migrate`", current, s.expected)
	}
	return nil
}

// Close releases the resources of the check. The pool stays open.
func (s *Schema) Close() error { return s.provider.Close() }

// IsUniqueViolation reports whether err is a violation of the named unique
// constraint or index.
func IsUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
