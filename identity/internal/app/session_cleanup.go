package app

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"
)

const (
	sessionCleanupInterval  = 5 * time.Minute
	sessionCleanupGrace     = time.Hour
	sessionCleanupBatchSize = 10
	tokenCleanupBatchSize   = 100
	sessionCleanupBudget    = 5 * time.Second
)

type expiredCleaner func(context.Context, time.Time, int) (int64, error)

func (a *App) runSessionCleanup(ctx context.Context) {
	ticker := time.NewTicker(sessionCleanupInterval)
	defer ticker.Stop()
	for {
		a.cleanExpiredSessions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) cleanExpiredSessions(ctx context.Context) {
	cutoff := time.Now().UTC().Add(-sessionCleanupGrace)
	fixedCutoff := func() time.Time { return cutoff }
	a.drainExpired(ctx, a.tokens, func() time.Time { return time.Now().UTC() }, tokenCleanupBatchSize, "expired account token cleanup failed", "", "")
	a.drainExpired(ctx, a.sessions, fixedCutoff, sessionCleanupBatchSize, "expired session cleanup failed", "deleted_sessions", "expired sessions deleted")
}

func (a *App) drainExpired(
	ctx context.Context,
	clean expiredCleaner,
	cutoff func() time.Time,
	batchSize int,
	errMsg, countField, doneMsg string,
) {
	if clean == nil {
		return
	}
	cycleCtx, cancel := context.WithTimeout(ctx, sessionCleanupBudget)
	defer cancel()
	var total int64
	for cycleCtx.Err() == nil {
		deleted, err := clean(cycleCtx, cutoff(), batchSize)
		if err != nil {
			if ctx.Err() == nil {
				fields := logger.ErrorFields(err)
				if countField != "" {
					fields = append([]zap.Field{zap.Int64(countField, total)}, fields...)
				}
				a.log.Error(errMsg, fields...)
			}
			return
		}
		total += deleted
		if deleted < int64(batchSize) {
			break
		}
	}
	if doneMsg != "" && total > 0 {
		a.log.Info(doneMsg, zap.Int64("count", total))
	}
}
