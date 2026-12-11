package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) LockItem(ctx context.Context, itemID uuid.UUID) error {
	opCtx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return fmt.Errorf("lock item: %w", err)
	}
	defer cancel()

	const query = `SELECT pg_advisory_xact_lock($1, pg_catalog.hashtext($2))`
	if _, err := r.executor(opCtx).Exec(opCtx, query, advisoryLockItem, itemID.String()); err != nil {
		return fmt.Errorf("lock item: %w", err)
	}
	return nil
}

func (r *Repository) RequireLiveItem(ctx context.Context, itemID uuid.UUID) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `SELECT EXISTS (SELECT 1 FROM delivery.item_tombstones WHERE item_id = $1)`
	var deleted bool
	if err := r.executor(opCtx).QueryRow(opCtx, query, itemID).Scan(&deleted); err != nil {
		return fmt.Errorf("check item tombstone: %w", err)
	}
	if deleted {
		return domain.ErrNotFound
	}
	return nil
}

func (r *Repository) CancelItem(
	ctx context.Context,
	itemID uuid.UUID,
	version int64,
	deletedAt, now time.Time,
) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	db := r.executor(opCtx)
	const tombstoneQuery = `
		INSERT INTO delivery.item_tombstones (item_id, item_version, deleted_at, recorded_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (item_id) DO UPDATE
		SET item_version = EXCLUDED.item_version,
		    deleted_at = EXCLUDED.deleted_at
		WHERE item_tombstones.item_version < EXCLUDED.item_version
	`
	if _, err := db.Exec(opCtx, tombstoneQuery, itemID, version, deletedAt, now); err != nil {
		return fmt.Errorf("record item tombstone: %w", err)
	}

	const cancelQuery = `
		WITH targets AS (
			SELECT id
			FROM delivery.deliveries
			WHERE item_id = $1 AND state IN ('pending', 'received')
			ORDER BY id
			FOR UPDATE
		)
		UPDATE delivery.deliveries AS d
		SET state = 'cancelled', cancelled_at = $2, received_at = NULL
		FROM targets AS t
		WHERE d.id = t.id
	`
	if _, err := db.Exec(opCtx, cancelQuery, itemID, now); err != nil {
		return fmt.Errorf("cancel deleted item deliveries: %w", err)
	}
	return nil
}
