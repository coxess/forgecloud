package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/identity"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/telemetry"
)

// loop is background work that only the holder of the scheduler lock does.
type loop struct {
	name string
	// first is the wait before the first run, every the wait between runs.
	first, every time.Duration
	work         func(context.Context) error
}

// maintenance returns the loops of docs/02-architecture/control-plane.md that
// exist in this phase.
func maintenance(fleet *servers.Service, identities *identity.Service, samples *telemetry.Service, recorder *audit.Recorder, names *domains.Service) []loop {
	return []loop{
		{name: "offline sweeper", first: 15 * time.Second, every: 15 * time.Second, work: fleet.SweepSilent},
		{name: "retention", first: time.Minute, every: time.Hour, work: func(ctx context.Context) error {
			// Each purge runs even when another fails.
			_, auditErr := recorder.Purge(ctx)
			return errors.Join(
				samples.Purge(ctx),
				identities.Purge(ctx),
				fleet.Purge(ctx),
				auditErr,
			)
		}},
		{name: "domain check", first: 15 * time.Second, every: 15 * time.Second, work: names.CheckPending},
		{name: "certificate check", first: time.Minute, every: 24 * time.Hour, work: fleet.CheckExpiring},
	}
}

// jobLoops expire overdue jobs and forget old idempotency keys.
func jobLoops(dispatcher *jobs.Dispatcher, store jobs.Store, agents deployments.Agents, now func() time.Time) []loop {
	return []loop{
		{name: "job deadlines", first: jobs.SweepInterval, every: jobs.SweepInterval, work: func(ctx context.Context) error {
			swept, err := dispatcher.Sweep(ctx)
			for _, job := range swept.Cancel {
				agents.Cancel(job.ServerID, job.ID)
			}
			for _, server := range swept.Wake {
				agents.Wake(server)
			}
			return err
		}},
		{name: "idempotency keys", first: time.Minute, every: time.Hour, work: func(ctx context.Context) error {
			return store.PurgeIdempotency(ctx, now().Add(-24*time.Hour))
		}},
	}
}

func (l loop) run(ctx context.Context, leader func() bool, log *slog.Logger) {
	timer := time.NewTimer(l.first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if leader() {
			if err := l.safely(ctx); err != nil && ctx.Err() == nil {
				log.Error("background task failed", slog.String("task", l.name), slog.Any("error", err))
			}
		}
		timer.Reset(l.every)
	}
}

// safely keeps a failing task from ending the process.
func (l loop) safely(ctx context.Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v\n%s", v, debug.Stack())
		}
	}()
	return l.work(ctx)
}
