package app

import (
	"context"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

func reconcile(ctx context.Context, lifecycle *delivery.Lifecycle, log *zap.Logger) {
	cursor := uuid.Nil()
	for ctx.Err() == nil {
		pageCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		next, done, err := lifecycle.ReconcilePage(pageCtx, cursor)
		cancel()
		delay := 100 * time.Millisecond
		switch {
		case err != nil:
			if ctx.Err() == nil {
				log.Warn("delivery item reconciliation failed", logger.ErrorFields(err)...)
			}
			delay = time.Minute
		case done:
			cursor = uuid.Nil()
			delay = time.Minute
		default:
			cursor = next
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
