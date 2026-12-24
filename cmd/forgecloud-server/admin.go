package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/database"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/logging"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// openDatabase returns a pool after checking that the schema matches this
// build. The returned function closes both.
func openDatabase(ctx context.Context, dsn secret.String) (*openedDatabase, error) {
	pool, err := database.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	schema, err := database.NewSchema(pool)
	if err != nil {
		pool.Close()
		return nil, err
	}
	db := &openedDatabase{pool: pool, schema: schema}
	if err := schema.Check(ctx); err != nil {
		db.close()
		return nil, err
	}
	return db, nil
}

func (a *app) migrate(ctx context.Context) error {
	l := a.loader()
	dsn, level := l.databaseURL(), l.logLevel()
	if err := l.err(); err != nil {
		return err
	}
	pool, err := database.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	applied, err := database.Migrate(ctx, pool)
	if err != nil {
		return err
	}
	logging.New(a.stderr, level).Info("database is up to date", slog.Int("migrations_applied", applied))
	return nil
}

// createCA makes the certificate authority at installation. It never replaces
// one, since agents trust only the CA they were enrolled with.
func (a *app) createCA() error {
	l := a.loader()
	keys, dir := l.keyring(), l.Required(envCADir)
	if err := l.err(); err != nil {
		return err
	}
	box := secrets.NewBox(keys)
	_, err := ca.Load(dir, box, time.Now)
	switch {
	case err == nil:
		return fmt.Errorf("%s already holds a certificate authority, which is never replaced", dir)
	case !errors.Is(err, ca.ErrNotFound):
		return err
	}
	authority, err := ca.Create(dir, box, time.Now)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Created the certificate authority in %s.\nPin: %s\n", dir, authority.Pin())
	return nil
}

// createBootstrapToken prints a token for creating the first administrator.
// Only the token goes to standard output.
func (a *app) createBootstrapToken(ctx context.Context) error {
	l := a.loader()
	dsn, level := l.databaseURL(), l.logLevel()
	if err := l.err(); err != nil {
		return err
	}
	db, err := openDatabase(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.close()
	log := logging.New(a.stderr, level)
	recorder := audit.NewRecorder(audit.NewSQLStore(db.pool), log)
	identities, err := identity.NewService(ctx, identity.NewSQLStore(db.pool), identity.NewHasher(identity.DefaultParams, 1), recorder, time.Now)
	if err != nil {
		return err
	}
	token, expires, err := identities.CreateBootstrapToken(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, token.Expose())
	setup := "the setup page"
	if public := a.getenv(envPublicURL); public != "" {
		setup = public + "/setup"
	}
	fmt.Fprintf(a.stderr, "Enter this token at %s before %s to create the first administrator.\n", setup, expires.UTC().Format(time.RFC3339))
	return nil
}
