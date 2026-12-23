package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coxess/forgecloud/internal/gen/dbgen"
)

// schedulerLockKey identifies the advisory lock of the scheduler. It differs
// from the lock goose uses.
const schedulerLockKey int64 = 0x666f7267656c6f63 // "forgeloc"

// ErrLockHeld means another Control Plane process holds the scheduler lock.
var ErrLockHeld = errors.New("another forgecloud-server is already running against this database")

// SchedulerLock is a session advisory lock on a dedicated connection. Only the
// holder runs the background loops.
type SchedulerLock struct {
	config *pgx.ConnConfig
	log    *slog.Logger
	conn   *pgx.Conn
	held   atomic.Bool
}

// AcquireSchedulerLock takes the lock, retrying for wait so that a restart can
// overlap with the shutdown of the previous process.
func AcquireSchedulerLock(ctx context.Context, pool *pgxpool.Pool, wait time.Duration, log *slog.Logger) (*SchedulerLock, error) {
	l := &SchedulerLock{config: pool.Config().ConnConfig.Copy(), log: log}
	deadline := time.Now().Add(wait)
	for {
		err := l.connect(ctx)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, ErrLockHeld) || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Held reports whether this process currently holds the lock.
func (l *SchedulerLock) Held() bool { return l.held.Load() }

// Keep checks the connection every interval and takes the lock again after the
// database restarts. It returns when ctx is done.
func (l *SchedulerLock) Keep(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if l.conn != nil {
			pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
			err := l.conn.Ping(pingCtx)
			cancel()
			if err == nil {
				continue
			}
			l.log.Warn("scheduler lock connection lost", slog.Any("error", err))
			l.drop(ctx)
		}
		if err := l.connect(ctx); err != nil {
			l.log.Warn("cannot take the scheduler lock again", slog.Any("error", err))
			continue
		}
		l.log.Info("scheduler lock taken again")
	}
}

// Close releases the lock. It must not run concurrently with Keep.
func (l *SchedulerLock) Close(ctx context.Context) {
	if l.conn == nil {
		return
	}
	if _, err := dbgen.New(l.conn).AdvisoryUnlock(ctx, schedulerLockKey); err != nil {
		l.log.Debug("release scheduler lock", slog.Any("error", err))
	}
	l.drop(ctx)
}

func (l *SchedulerLock) drop(ctx context.Context) {
	l.held.Store(false)
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = l.conn.Close(closeCtx)
	l.conn = nil
}

func (l *SchedulerLock) connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, l.config.Copy())
	if err != nil {
		return fmt.Errorf("connect for scheduler lock: %w", err)
	}
	ok, err := dbgen.New(conn).TryAdvisoryLock(ctx, schedulerLockKey)
	if err != nil {
		_ = conn.Close(ctx)
		return fmt.Errorf("take scheduler lock: %w", err)
	}
	if !ok {
		_ = conn.Close(ctx)
		return ErrLockHeld
	}
	l.conn = conn
	l.held.Store(true)
	return nil
}
