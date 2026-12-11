package republish

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type Target struct {
	ItemID     uuid.UUID
	RunID      uuid.UUID
	Generation int64
}

type Repository interface {
	ListDueRepublish(ctx context.Context, cutoff time.Time, limit int) ([]Target, error)
	LockRepublishItem(ctx context.Context, itemID uuid.UUID) (int64, error)
	ClaimRepublish(ctx context.Context, target Target, cutoff, now time.Time) (bool, error)
	AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error
}
