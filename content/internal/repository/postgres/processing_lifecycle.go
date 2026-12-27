package postgres

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func (r *Repository) NextItemEventVersion(
	ctx context.Context,
	ownerID, itemID uuid.UUID,
) (int64, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.items
		SET event_version = event_version + 1
		WHERE owner_id = $1 AND id = $2
		RETURNING event_version
	`
	var version int64
	if err := r.executor(ctx).QueryRow(ctx, query, ownerID, itemID).Scan(&version); err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "22003" {
			return 0, domain.ErrProcessingCounterExhausted
		}
		return 0, fmt.Errorf("increment item event version: %w", err)
	}
	return version, nil
}

func (r *Repository) CreateItemTombstone(
	ctx context.Context,
	tombstone usecase.ItemTombstone,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO content.item_tombstones (item_id, deleted_generation, event_version, deleted_at)
		VALUES ($1, $2, $3, $4)
	`
	_, err := r.executor(ctx).Exec(
		ctx,
		query,
		tombstone.ItemID,
		tombstone.DeletedGeneration,
		tombstone.EventVersion,
		tombstone.DeletedAt,
	)
	if err != nil {
		return fmt.Errorf("insert item tombstone: %w", err)
	}
	return nil
}

func (r *Repository) GetItemTombstone(
	ctx context.Context,
	itemID uuid.UUID,
) (usecase.ItemTombstone, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT item_id, deleted_generation, event_version, deleted_at
		FROM content.item_tombstones
		WHERE item_id = $1
	`
	var value usecase.ItemTombstone
	err := r.executor(ctx).QueryRow(ctx, query, itemID).Scan(
		&value.ItemID,
		&value.DeletedGeneration,
		&value.EventVersion,
		&value.DeletedAt,
	)
	if err != nil {
		return usecase.ItemTombstone{}, fmt.Errorf("query item tombstone: %w", err)
	}
	return value, nil
}
