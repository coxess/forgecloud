package main

import (
	"context"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	"github.com/coxess/forgecloud/internal/agent/build"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/egress"
	"github.com/coxess/forgecloud/internal/agent/executor"
	"github.com/coxess/forgecloud/internal/agent/jobs"
	"github.com/coxess/forgecloud/internal/agent/logship"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/agent/router"
	"github.com/coxess/forgecloud/internal/agent/runtime"
)

// buildSecrets is on tmpfs, so that credentials never reach the disk.
const buildSecrets = "/run/forgecloud-agent/build"

var appSubnets = netip.MustParsePrefix("10.213.0.0/16")

// worker is everything that runs jobs.
type worker struct {
	executor *executor.Executor
	runtime  *runtime.Runtime
	builder  build.Builder
	guard    func(context.Context) error
	logger   *slog.Logger
}

func newWorker(dir string, journal *jobs.Journal, docker *dockerx.Client, limits policy.Policy, logger *slog.Logger) (*worker, error) {
	// Logs of earlier runs cannot be resumed: their sequence is lost.
	spool := filepath.Join(dir, "work", "logs")
	if err := os.RemoveAll(spool); err != nil {
		return nil, err
	}
	if err := atomicfile.MkdirAll(spool, 0o700); err != nil {
		return nil, err
	}
	state, err := runtime.OpenState(filepath.Join(dir, "state.json"))
	if err != nil {
		return nil, err
	}
	routes := &router.Router{
		Store: state,
		Load:  router.SocketLoader(filepath.Join(dir, "caddy", "admin", router.AdminSocket)),
	}
	guard := egress.New(docker, nil)
	containers, err := runtime.New(runtime.Options{
		Docker: docker, State: state, Router: routes, Policy: limits, Dir: dir,
		Subnets: appSubnets, Guard: guard.EnsureApps, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	builder := build.New(build.Options{Docker: docker, Guard: guard, Policy: limits, WorkDir: filepath.Join(dir, "work"), SecretDir: buildSecrets})
	return &worker{
		runtime: containers, builder: builder, logger: logger,
		guard: guard.Ensure,
		executor: executor.New(executor.Options{
			Journal: journal, Runtime: containers, Builder: builder, Router: routes,
			Logs: logship.New(spool, logger), Policy: limits, Logger: logger,
		}),
	}, nil
}

// start recovers interrupted jobs and then monitors until ctx ends. Recovery
// runs before connecting, so that no offer overtakes it. Docker being down does
// not keep the agent from connecting.
func (w *worker) start(ctx context.Context) <-chan struct{} {
	if err := w.builder.Cleanup(ctx); err != nil {
		w.logger.Warn("clean up builds", "error", err)
	}
	if err := w.guard(ctx); err != nil {
		w.logger.Error("build network rules, builds are refused until they are installed", "error", err)
	}
	w.executor.Recover(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.runtime.Monitor(ctx)
	}()
	return done
}
