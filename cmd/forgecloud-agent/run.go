package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	"github.com/coxess/forgecloud/internal/agent/connection"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/jobs"
	"github.com/coxess/forgecloud/internal/agent/metrics"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/shared/logging"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// serve is the run command: it keeps this server connected until ctx ends.
func (a *app) serve(ctx context.Context, args []string) error {
	if err := a.parse(flag.NewFlagSet("run", flag.ContinueOnError), args); err != nil {
		return err
	}
	s, err := a.settings()
	if err != nil {
		return err
	}
	logger := logging.New(a.stderr, s.logLevel)
	if s.server == "" {
		return fmt.Errorf("%s does not name the Control Plane, enrol this server first", envPath)
	}
	limits, err := policy.Load(a.path(policyPath))
	if err != nil {
		return err
	}
	state := a.path(stateDir)
	if err := atomicfile.MkdirAll(state, 0o700); err != nil {
		return fmt.Errorf("create the state directory: %w", err)
	}
	journal, err := jobs.Open(a.path(jobsDir), nil)
	if err != nil {
		return err
	}
	docker, err := dockerx.New(a.docker)
	if err != nil {
		return err
	}
	defer docker.Close()

	work, err := newWorker(state, journal, docker, limits, logger)
	if err != nil {
		return err
	}

	status := filepath.Join(state, filepath.Base(statusPath))
	client, err := connection.New(connection.Options{
		Handler: work.executor,
		Server:  s.server,
		Store:   connection.NewStore(a.path(identityDir)),
		Journal: journal,
		Sampler: metrics.New("/proc", state),
		Docker:  docker,
		Info:    metrics.HostInfo("/proc", "/etc/os-release"),
		Logger:  logger,
		Timings: a.timings,
		OnState: func(state connection.State, serverID string) {
			err := connection.WriteStatus(status, connection.Status{
				State: state, ServerID: serverID, AgentVersion: version.Version, ChangedAt: time.Now().UTC(),
			})
			if err != nil {
				logger.Warn("write status", "error", err)
			}
		},
	})
	if err != nil {
		return err
	}
	logger.Info("agent starting", "version", version.Version, "control_plane", s.server, "policy", limits)

	ctx, cancel := context.WithCancel(ctx)
	stopped := work.start(ctx)
	// Jobs are interrupted before the monitor ends and Docker is closed.
	defer func() {
		cancel()
		work.executor.Close()
		<-stopped
	}()
	pruned := make(chan struct{})
	go func() {
		defer close(pruned)
		tick := time.NewTicker(24 * time.Hour)
		defer tick.Stop()
		for {
			if err := journal.Prune(); err != nil {
				logger.Warn("prune job journal", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	defer func() {
		cancel()
		<-pruned
	}()

	err = client.Run(ctx)
	switch {
	case errors.Is(err, connection.ErrEnrolmentRequired):
		logger.Error("this server must be enrolled again: create a token in the dashboard and run the installer with --reenroll", "error", err)
	case err == nil:
		logger.Info("agent stopped")
	}
	return err
}
