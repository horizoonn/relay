package app

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
)

func runReceiptCleanup(ctx context.Context, repo *deliverypg.Repository, log *zap.Logger, historyRetention time.Duration) {
	var nextHistoryCleanup time.Time
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := errors.Join(
				repo.DeleteExpiredReceipts(queryCtx, now.UTC()),
				repo.DeleteExpiredLifecycle(queryCtx, now.UTC()),
			)
			cancel()
			if historyRetention > 0 && !now.Before(nextHistoryCleanup) {
				historyCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				historyErr := repo.DeleteExpiredHistory(historyCtx, now.UTC().Add(-historyRetention))
				stop()
				if historyErr == nil {
					nextHistoryCleanup = now.Add(10 * time.Minute)
				}
				err = errors.Join(err, historyErr)
			}
			if err != nil && ctx.Err() == nil {
				log.Warn("delivery retention cleanup failed", logger.ErrorFields(err)...)
			}
		}
	}
}
