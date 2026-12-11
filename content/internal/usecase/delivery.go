package usecase

import (
	"context"
	"uuid"
)

const MaxDeliveryItems = 50

type DeliveryCard struct {
	ItemID       uuid.UUID
	SourceType   string
	DisplayTitle *string
}

type DeliveryReader interface {
	ListExistingDeliveryItems(ctx context.Context, itemIDs []uuid.UUID) ([]uuid.UUID, error)
	ListDeliveryCards(ctx context.Context, ownerID uuid.UUID, itemIDs []uuid.UUID) ([]DeliveryCard, error)
}
