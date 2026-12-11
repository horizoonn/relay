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
	cycleCtx, cancel := context.WithTimeout(ctx, sessionCleanupBudget)
	defer cancel()
	cutoff := time.Now().UTC().Add(-sessionCleanupGrace)
	if a.tokens != nil {
		for cycleCtx.Err() == nil {
			deleted, err := a.tokens(cycleCtx, time.Now().UTC(), tokenCleanupBatchSize)
			if err != nil {
				if ctx.Err() == nil {
					a.log.Error("expired account token cleanup failed", logger.ErrorFields(err)...)
				}
				break
			}
			if deleted < tokenCleanupBatchSize {
				break
			}
		}
	}
	var total int64
	for cycleCtx.Err() == nil {
		deleted, err := a.sessions(cycleCtx, cutoff, sessionCleanupBatchSize)
		if err != nil {
			if ctx.Err() == nil {
				a.log.Error("expired session cleanup failed", append([]zap.Field{
					zap.Int64("deleted_sessions", total),
				}, logger.ErrorFields(err)...)...)
			}
			return
		}
		total += deleted
		if deleted < sessionCleanupBatchSize {
			break
		}
	}
	if total > 0 {
		a.log.Info("expired sessions deleted", zap.Int64("count", total))
	}
}
