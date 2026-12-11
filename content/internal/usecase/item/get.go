package item

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

func (s *Service) Get(
	ctx context.Context,
	ownerID, itemID uuid.UUID,
) (usecase.ItemDetail, error) {
	if ownerID == uuid.Nil() || itemID == uuid.Nil() {
		return usecase.ItemDetail{}, ErrInvalidRequest
	}
	item, err := s.repository.GetDetail(ctx, ownerID, itemID)
	if err != nil {
		return usecase.ItemDetail{}, fmt.Errorf("get item: %w", err)
	}
	if item.OwnerID() != ownerID || item.ID() != itemID {
		return usecase.ItemDetail{}, ErrItemNotFound
	}
	return item, nil
}
