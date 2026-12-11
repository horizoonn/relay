package outbox

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type Stats struct {
	Pending         int64
	Quarantined     int64
	OldestPendingAt time.Time
}

type Repository interface {
	ListPendingOutbox(ctx context.Context, now time.Time, limit int) ([]usecase.OutboxEvent, error)
	MarkOutboxPublished(ctx context.Context, eventID uuid.UUID, publishedAt time.Time) error
	ScheduleOutboxRetry(ctx context.Context, eventID uuid.UUID, nextAttemptAt time.Time) error
	QuarantineOutbox(ctx context.Context, eventID uuid.UUID, quarantinedAt time.Time) error
	OutboxStats(ctx context.Context) (Stats, error)
}

type Message struct {
	Topic string
	Key   string
	Value []byte
}

type Publisher interface {
	Publish(ctx context.Context, message Message) error
}
