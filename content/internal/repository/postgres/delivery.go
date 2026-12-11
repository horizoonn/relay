package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

func (r *Repository) ListDeliveryCards(
	ctx context.Context,
	ownerID uuid.UUID,
	ids []uuid.UUID,
) ([]usecase.DeliveryCard, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id, source_type, display_title
		FROM content.items
		WHERE owner_id = $1 AND id = ANY($2::uuid[]) AND source_type IN ('url', 'text')
	`
	rows, err := r.executor(ctx).Query(ctx, query, ownerID, ids)
	if err != nil {
		return nil, fmt.Errorf("list delivery cards: %w", err)
	}
	defer rows.Close()

	cards := make([]usecase.DeliveryCard, 0, len(ids))
	for rows.Next() {
		var card usecase.DeliveryCard
		if err := rows.Scan(&card.ItemID, &card.SourceType, &card.DisplayTitle); err != nil {
			return nil, fmt.Errorf("scan delivery card: %w", err)
		}
		cards = append(cards, card)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate delivery cards: %w", err)
	}
	return cards, nil
}

func (r *Repository) ListExistingDeliveryItems(
	ctx context.Context,
	ids []uuid.UUID,
) ([]uuid.UUID, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id
		FROM content.items
		WHERE id = ANY($1::uuid[])
	`
	rows, err := r.executor(ctx).Query(ctx, query, ids)
	if err != nil {
		return nil, fmt.Errorf("list existing delivery items: %w", err)
	}
	defer rows.Close()

	var present []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan existing delivery item: %w", err)
		}
		present = append(present, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate existing delivery items: %w", err)
	}
	return present, nil
}
