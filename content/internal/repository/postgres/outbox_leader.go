package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const advisoryLockOutboxLeader = 7104

type OutboxLeader struct {
	pool *pgxpool.Pool
}

func NewOutboxLeader(pool *pgxpool.Pool) *OutboxLeader {
	return &OutboxLeader{pool: pool}
}

func (l *OutboxLeader) WithOutboxLeadership(
	ctx context.Context,
	fn func(context.Context) error,
) (acquired bool, runErr error) {
	acquireCtx, cancelAcquire := context.WithTimeout(ctx, 5*time.Second)
	conn, err := l.pool.Acquire(acquireCtx)
	cancelAcquire()
	if err != nil {
		return false, fmt.Errorf("acquire outbox leadership connection: %w", err)
	}
	defer conn.Release()

	lockCtx, cancelLock := context.WithTimeout(ctx, time.Second)
	err = conn.QueryRow(lockCtx, `SELECT pg_try_advisory_lock($1, 1)`, advisoryLockOutboxLeader).Scan(&acquired)
	cancelLock()

	if err != nil || acquired {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			runErr = errors.Join(runErr, conn.Conn().Close(closeCtx))
		}()
	}
	if err != nil {
		return false, fmt.Errorf("lock outbox publisher: %w", err)
	}
	if !acquired {
		return false, nil
	}

	leaderCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-leaderCtx.Done():
				done <- nil
				return
			case <-ticker.C:
				pingCtx, cancel := context.WithTimeout(leaderCtx, time.Second)
				pingErr := conn.Ping(pingCtx)
				cancel()
				if pingErr != nil {
					stop()
					done <- errors.New("outbox leadership connection lost")
					return
				}
			}
		}
	}()

	runErr = fn(leaderCtx)
	stop()
	return true, errors.Join(runErr, <-done)
}
