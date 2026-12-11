package worker

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"
)

const (
	receiptCleanupInterval  = 5 * time.Minute
	receiptCleanupBatchSize = 1000
	receiptCleanupGrace     = time.Hour
)

type ReceiptCleaner interface {
	DeleteExpiredReceipts(ctx context.Context, before time.Time, limit int) (int64, error)
}

type ReceiptCleanup struct {
	cleaner ReceiptCleaner
	log     *zap.Logger
}

func NewReceiptCleanup(cleaner ReceiptCleaner, log *zap.Logger) *ReceiptCleanup {
	return &ReceiptCleanup{
		cleaner: cleaner,
		log:     log,
	}
}

func (w *ReceiptCleanup) Run(ctx context.Context) {
	ticker := time.NewTicker(receiptCleanupInterval)
	defer ticker.Stop()
	for {
		w.cleanExpired(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *ReceiptCleanup) cleanExpired(ctx context.Context) {
	var total int64
	cutoff := time.Now().Add(-receiptCleanupGrace)
	for ctx.Err() == nil {
		deleted, err := w.cleaner.DeleteExpiredReceipts(ctx, cutoff, receiptCleanupBatchSize)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Error("delete expired Capture receipts", logger.ErrorFields(err)...)
			}
			return
		}
		total += deleted
		if deleted < receiptCleanupBatchSize {
			break
		}
	}
	if total > 0 {
		w.log.Info("expired Capture receipts deleted", zap.Int64("count", total))
	}
}
