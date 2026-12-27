package worker

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
)

const (
	RetentionPeriod    = 30 * 24 * time.Hour
	RetentionBatchSize = 100
	retentionInterval  = time.Minute
)

type RetentionStore interface {
	PruneExpired(ctx context.Context, cutoff time.Time, limit int) (domain.RetentionStats, error)
}

type Cleaner struct {
	store   RetentionStore
	metrics *observability.Metrics
	log     *zap.Logger
}

func NewCleaner(store RetentionStore, metrics *observability.Metrics, log *zap.Logger) *Cleaner {
	return &Cleaner{
		store:   store,
		metrics: metrics,
		log:     log,
	}
}

func (w *Cleaner) Run(ctx context.Context) {
	var fullBatches int
	for ctx.Err() == nil {
		now := time.Now().UTC()
		stats, err := w.store.PruneExpired(ctx, now.Add(-RetentionPeriod), RetentionBatchSize)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			outcome := "internal_error"
			if errors.Is(err, context.DeadlineExceeded) {
				outcome = "timeout"
			}
			w.metrics.ObserveCleanup(outcome, 0, 0, 0)
			fields := append(
				[]zap.Field{zap.String("reason", outcome)},
				logger.ErrorFields(err)...,
			)
			w.log.Warn("Processing retention interrupted", fields...)
		} else {
			w.metrics.ObserveCleanup("success", stats.Inbox, stats.Runs, stats.Cancellations)
			w.log.Info(
				"Processing retention batch",
				zap.Int64("inbox", stats.Inbox),
				zap.Int64("runs", stats.Runs),
				zap.Int64("cancellations", stats.Cancellations),
			)
		}
		delay := retentionInterval
		if err == nil && max(stats.Inbox, stats.Runs, stats.Cancellations) == RetentionBatchSize && fullBatches < 4 {
			fullBatches++
			delay = time.Second
		} else {
			fullBatches = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
