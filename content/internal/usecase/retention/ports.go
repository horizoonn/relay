package retention

import (
	"context"
	"time"
)

type Stats struct {
	Published     int64
	Tombstones    int64
	RetryReceipts int64
}

type Repository interface {
	DeletePublishedOutbox(ctx context.Context, cutoff time.Time, limit int) (int64, error)
	DeleteExpiredItemTombstones(ctx context.Context, cutoff time.Time, limit int) (int64, error)
	DeleteExpiredRetryReceipts(ctx context.Context, cutoff time.Time, limit int) (int64, error)
}
