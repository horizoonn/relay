package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase/capture"
)

func (r *Repository) FindByNormalizedURL(
	ctx context.Context,
	ownerID uuid.UUID,
	normalizedURL string,
) (domain.Item, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.Item{}, err
	}
	defer cancel()

	const query = `
		SELECT ` + itemColumns + `
		FROM content.items
		WHERE owner_id = $1 AND source_type = 'url' AND normalized_url_hash = $2
		FOR UPDATE
	`
	hash := sha256.Sum256([]byte(normalizedURL))
	row := r.executor(ctx).QueryRow(ctx, query, ownerID, hash[:])
	var stored itemRow
	if scanErr := stored.scan(row); scanErr != nil {
		if errors.Is(scanErr, pgx.ErrNoRows) {
			return domain.Item{}, capture.ErrURLItemNotFound
		}
		return domain.Item{}, fmt.Errorf("find URL item: %w", scanErr)
	}
	record, err := stored.toDomain()
	if err != nil {
		return domain.Item{}, fmt.Errorf("restore URL item: %w", err)
	}
	return record, nil
}

func (r *Repository) GetProcessingItemForUpdate(
	ctx context.Context,
	itemID uuid.UUID,
) (domain.Item, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.Item{}, err
	}
	defer cancel()

	const query = `
		SELECT ` + itemColumns + `
		FROM content.items
		WHERE id = $1
		FOR UPDATE
	`
	return scanItem(r.executor(ctx).QueryRow(ctx, query, itemID), "lock processing item")
}
