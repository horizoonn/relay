package item

import (
	"context"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type Repository interface {
	GetDetail(ctx context.Context, ownerID, itemID uuid.UUID) (usecase.ItemDetail, error)
	GetForUpdate(ctx context.Context, ownerID, itemID uuid.UUID) (domain.Item, error)
	Update(ctx context.Context, item domain.Item) error
	Delete(ctx context.Context, ownerID, itemID uuid.UUID) error
}

type ProcessingRepository interface {
	GetProcessingIntentForUpdate(
		ctx context.Context,
		itemID uuid.UUID,
	) (domain.ProcessingIntent, error)
	NextItemEventVersion(ctx context.Context, ownerID, itemID uuid.UUID) (int64, error)
	CreateItemTombstone(ctx context.Context, tombstone usecase.ItemTombstone) error
	AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error
}
