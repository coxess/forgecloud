package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/server/database"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/gateway"
	"github.com/coxess/forgecloud/internal/server/httpapi"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/logs"
	"github.com/coxess/forgecloud/internal/server/projects"
	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/logging"
	"github.com/coxess/forgecloud/internal/shared/version"
)

const (
	// lockWait lets a restart overlap with the shutdown of the old process.
	lockWait         = 30 * time.Second
	lockPingInterval = 5 * time.Second
	// shutdownTimeout is the time requests get after SIGTERM.
	shutdownTimeout = 20 * time.Second
)

type openedDatabase struct {
	pool   *pgxpool.Pool
	schema *database.Schema
}

func (db *openedDatabase) close() {
	_ = db.schema.Close()
	db.pool.Close()
}

// serve runs the Control Plane until ctx ends.
func (a *app) serve(ctx context.Context) error {
	cfg, err := a.serveConfig()
	if err != nil {
		return err
	}
	log := logging.New(a.stderr, cfg.logLevel)
	log.Info("starting", slog.String("version", version.Version), cfg.logAttrs(a.getenv))
	if cfg.devMode {
		log.Warn("development mode is on, do not use it in production")
	}
	if _, err := os.Stat(filepath.Join(cfg.installDir, "agent.sh")); err != nil {
		log.Warn("the agent installer is missing, so install commands will not work",
			slog.String("install_dir", cfg.installDir), slog.Any("error", err))
	}

	authority, err := ca.Load(cfg.caDir, secrets.NewBox(cfg.keys), time.Now)
	if errors.Is(err, ca.ErrNotFound) {
		return fmt.Errorf("no certificate authority in %s, create one with `forgecloud-server admin create-ca`", cfg.caDir)
	}
	if err != nil {
		return err
	}
	db, err := openDatabase(ctx, cfg.databaseURL)
	if err != nil {
		return err
	}
	defer db.close()
	lock, err := database.AcquireSchedulerLock(ctx, db.pool, lockWait, log)
	if err != nil {
		return err
	}
	// Closed after run, which waits for Keep to return.
	defer lock.Close(context.WithoutCancel(ctx))

	l, err := listen(cfg)
	if err != nil {
		return err
	}
	defer l.close()
	p, err := assemble(ctx, cfg, stores{
		identity:  identity.NewSQLStore(db.pool),
		servers:   servers.NewSQLStore(db.pool),
		telemetry: telemetry.NewSQLStore(db.pool),
		audit:     audit.NewSQLStore(db.pool),

		projects:     projects.NewSQLStore(db.pool),
		applications: applications.NewSQLStore(db.pool),
		domains:      domains.NewSQLStore(db.pool),
		jobs:         jobs.NewSQLStore(db.pool),
		logs:         logs.NewSQLStore(db.pool),
	}, authority, probes{schema: db.schema.Check, leader: lock.Held, pool: db.pool.Stat}, l, log)
	if err != nil {
		return err
	}
	p.tasks = append(p.tasks, func(ctx context.Context) { lock.Keep(ctx, lockPingInterval) })
	return p.run(ctx, l)
}

type listeners struct {
	http, agent, metrics net.Listener
}

func listen(cfg serveConfig) (listeners, error) {
	var l listeners
	for _, x := range []struct {
		listener *net.Listener
		name     string
		address  string
	}{
		{&l.http, envHTTPAddr, cfg.httpAddr},
		{&l.agent, envAgentAddr, cfg.agentAddr},
		{&l.metrics, envMetricsAddr, cfg.metricsAddr},
	} {
		listener, err := net.Listen("tcp", x.address)
		if err != nil {
			l.close()
			return listeners{}, fmt.Errorf("%s: %w", x.name, err)
		}
		*x.listener = listener
	}
	return l, nil
}

// close is safe after the servers closed their listeners.
func (l listeners) close() {
	for _, listener := range []net.Listener{l.http, l.agent, l.metrics} {
		if listener != nil {
			_ = listener.Close()
		}
	}
}

// stores are the persistence of the Control Plane.
type stores struct {
	identity  identity.Store
	servers   servers.Store
	telemetry telemetry.Store
	audit     audit.Store

	projects     projects.Store
	applications applications.Store
	domains      domains.Store
	jobs         jobs.Store
	logs         logs.Store
}

// probes report the state of the database.
type probes struct {
	// schema returns an error unless the database answers and is migrated.
	schema func(context.Context) error
	// leader reports whether this process holds the scheduler lock.
	leader func() bool
	// pool reports connection use, and may be nil.
	pool func() *pgxpool.Stat
}

// plane is the wired Control Plane.
type plane struct {
	api     http.Handler
	gateway *gateway.Gateway
	metrics http.Handler
	// tasks run until their context ends.
	tasks    []func(context.Context)
	schema   func(context.Context) error
	stopping atomic.Bool
	log      *slog.Logger
}

// assemble builds the services and handlers. The agent listener decides the
// port that install commands name.
func assemble(ctx context.Context, cfg serveConfig, st stores, authority *ca.Authority, pr probes, l listeners, log *slog.Logger) (*plane, error) {
	now := time.Now
	_, agentPort, err := net.SplitHostPort(l.agent.Addr().String())
	if err != nil {
		return nil, fmt.Errorf("read the agent port: %w", err)
	}
	recorder := audit.NewRecorder(st.audit, log)
	hasher := identity.NewHasher(identity.DefaultParams, runtime.GOMAXPROCS(0))
	identities, err := identity.NewService(ctx, st.identity, hasher, recorder, now)
	if err != nil {
		return nil, err
	}
	// The gateway and the service share the registry, so that revoking a
	// server closes its stream.
	registry := gateway.NewRegistry()
	samples := telemetry.NewService(st.telemetry, now)
	fleet := servers.NewService(st.servers, authority, samples, recorder, registry, log, now,
		servers.Config{PublicURL: cfg.publicURL, AgentPort: agentPort, Version: version.Version})
	box := secrets.NewBox(cfg.keys)
	teams := projects.NewService(st.projects, box, recorder, now)
	// The services below call each other through these hooks.
	var queue *deployments.Service
	apps := applications.NewService(st.applications, teams, box, recorder, log, now, applications.Config{
		Removed:       func(ctx context.Context, r applications.Removal) error { return queue.Removed(ctx, r) },
		RoutesChanged: registry.Wake,
	})
	names := domains.NewService(st.domains, teams, domains.NewResolver(cfg.dnsResolvers), recorder, now,
		domains.Config{Reserved: cfg.publicURL.Hostname(), RoutesChanged: registry.Wake})
	hub := logs.NewHub()
	queue = deployments.NewService(st.jobs, st.logs, apps, registry, box, recorder, log, now)
	dispatcher := jobs.NewDispatcher(st.jobs, apps, box, recorder, log, now, hub.Changed)
	agents, err := gateway.New(gateway.Options{
		Servers: fleet, Registry: registry, Authority: authority, Host: cfg.publicURL.Hostname(), Log: log, Now: now,
		Work: &gateway.Work{Jobs: dispatcher, Routes: names, Logs: st.logs, Hub: hub, ACMEEmail: cfg.acmeEmail},
	})
	if err != nil {
		return nil, err
	}

	metrics := newMetrics(registry.Count, pr.pool)
	p := &plane{gateway: agents, metrics: metrics.handler(), schema: pr.schema, log: log}
	p.api, err = httpapi.New(httpapi.Options{
		Projects: teams, Applications: apps, Domains: names,
		Deployments: queue, Live: &httpapi.Live{Hub: hub, Agents: registry},
		Identity: identities, Servers: fleet, Ready: p.ready, PublicURL: cfg.publicURL,
		TrustedProxies: cfg.proxies, InstallDir: cfg.installDir, Observe: metrics.observe, Log: log, Now: now,
	})
	if err != nil {
		return nil, err
	}
	for _, loop := range append(maintenance(fleet, identities, samples, recorder, names), jobLoops(dispatcher, st.jobs, registry, now)...) {
		p.tasks = append(p.tasks, func(ctx context.Context) { loop.run(ctx, pr.leader, log) })
	}
	return p, nil
}

// ready backs /readyz.
func (p *plane) ready(ctx context.Context) error {
	if p.stopping.Load() {
		return errors.New("shutting down")
	}
	return p.schema(ctx)
}

// run serves until ctx ends or a listener fails. Then it reports not ready,
// tells agents to reconnect and gives requests shutdownTimeout.
func (p *plane) run(ctx context.Context, l listeners) error {
	errorLog := slog.NewLogLogger(p.log.Handler(), slog.LevelWarn)
	api := &http.Server{
		Handler:           p.api,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Above the longest login delay. Downloads extend their own deadline.
		WriteTimeout:   time.Minute,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       errorLog,
	}
	metrics := &http.Server{
		Handler:           p.metrics,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		ErrorLog:          errorLog,
	}

	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()
	var tasks sync.WaitGroup
	for _, task := range p.tasks {
		tasks.Go(func() { task(work) })
	}

	failed := make(chan error, 3)
	var serving sync.WaitGroup
	serve := func(name string, fn func() error) {
		serving.Go(func() {
			if err := fn(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("%s: %w", name, err)
			}
		})
	}
	serve("HTTP API", func() error { return api.Serve(l.http) })
	serve("metrics", func() error { return metrics.Serve(l.metrics) })
	serve("agent gateway", func() error { return p.gateway.Serve(l.agent) })
	p.log.Info("serving", slog.String("http_addr", l.http.Addr().String()),
		slog.String("agent_addr", l.agent.Addr().String()), slog.String("metrics_addr", l.metrics.Addr().String()))

	var err error
	select {
	case <-ctx.Done():
		p.log.Info("shutting down")
	case err = <-failed:
		p.log.Error("a listener failed, shutting down", slog.Any("error", err))
	}
	p.stopping.Store(true)
	deadline, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	var down sync.WaitGroup
	down.Go(func() { p.gateway.Shutdown(deadline) })
	down.Go(func() {
		if api.Shutdown(deadline) != nil {
			_ = api.Close()
		}
	})
	down.Wait()
	_ = metrics.Close()
	stopWork()
	tasks.Wait()
	serving.Wait()
	p.log.Info("stopped")
	return err
}
