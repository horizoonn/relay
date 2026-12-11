package worker

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/content/internal/usecase/retention"
)

const retentionInterval = time.Minute

type Retention interface {
	Batch(ctx context.Context, now time.Time) (retention.Stats, error)
}

type Cleaner struct {
	service Retention
	log     *zap.Logger
}

func NewCleaner(service Retention, log *zap.Logger) *Cleaner {
	return &Cleaner{
		service: service,
		log:     log,
	}
}

func (w *Cleaner) Run(ctx context.Context) {
	for ctx.Err() == nil {
		stats, err := w.service.Batch(ctx, time.Now().UTC())
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.log.Warn("Content processing retention interrupted", logger.ErrorFields(err)...)
		} else {
			w.log.Info(
				"Content processing retention batch",
				zap.Int64("published", stats.Published),
				zap.Int64("tombstones", stats.Tombstones),
				zap.Int64("retry_receipts", stats.RetryReceipts),
			)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retentionInterval):
		}
	}
}
