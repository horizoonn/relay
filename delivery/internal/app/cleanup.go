package app

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
)

func runReceiptCleanup(ctx context.Context, repo *deliverypg.Repository, log *zap.Logger) {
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
			if err != nil && ctx.Err() == nil {
				log.Warn("delivery retention cleanup failed", logger.ErrorFields(err)...)
			}
		}
	}
}
