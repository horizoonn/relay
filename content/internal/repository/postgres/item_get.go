package postgres

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

func (r *Repository) Get(ctx context.Context, ownerID, itemID uuid.UUID) (domain.Item, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT ` + itemColumns + `
		FROM content.items
		WHERE owner_id = $1 AND id = $2
	`
	return scanItem(r.executor(ctx).QueryRow(ctx, query, ownerID, itemID), "query item")
}

func (r *Repository) GetForUpdate(
	ctx context.Context,
	ownerID, itemID uuid.UUID,
) (domain.Item, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.Item{}, err
	}
	defer cancel()

	const query = `
		SELECT ` + itemColumns + `
		FROM content.items
		WHERE owner_id = $1 AND id = $2
		FOR UPDATE
	`
	return scanItem(r.executor(ctx).QueryRow(ctx, query, ownerID, itemID), "lock item")
}

func (r *Repository) GetDetail(
	ctx context.Context,
	ownerID, itemID uuid.UUID,
) (usecase.ItemDetail, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT i.id, i.owner_id, i.source_type, i.original_url, i.normalized_url, i.source_text,
			i.display_title, i.review_status, i.created_at, i.updated_at, i.last_captured_at,
			i.kept_at, i.later_at,` + processingReadColumns + `, e.plain_text
		FROM content.items i` + processingReadJoins + `
		WHERE i.owner_id = $1 AND i.id = $2
	`
	var stored detailRow
	if err := stored.scan(r.executor(ctx).QueryRow(ctx, query, ownerID, itemID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return usecase.ItemDetail{}, itemusecase.ErrItemNotFound
		}
		return usecase.ItemDetail{}, fmt.Errorf("query item detail: %w", err)
	}
	detail, err := stored.toDetail()
	if err != nil {
		return usecase.ItemDetail{}, fmt.Errorf("restore item detail: %w", err)
	}
	return detail, nil
}
