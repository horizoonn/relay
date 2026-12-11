package postgres

import (
	"context"
	"fmt"
	"time"
)

func (r *Repository) DeleteExpiredReceipts(ctx context.Context, now time.Time) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH expired AS (
			SELECT owner_id, key
			FROM delivery.send_receipts
			WHERE expires_at <= $1
			ORDER BY expires_at, owner_id, key
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM delivery.send_receipts AS r
		USING expired AS e
		WHERE (r.owner_id, r.key) = (e.owner_id, e.key)
	`
	if _, err := r.executor(opCtx).Exec(opCtx, query, now, retentionBatchSize); err != nil {
		return fmt.Errorf("delete expired send receipts: %w", err)
	}
	return nil
}

func (r *Repository) DeleteExpiredLifecycle(ctx context.Context, now time.Time) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	db := r.executor(opCtx)
	cutoff := now.Add(-lifecycleRetention)

	const deleteTombstonesQuery = `
		WITH expired AS (
			SELECT item_id
			FROM delivery.item_tombstones
			WHERE recorded_at <= $1
			ORDER BY recorded_at, item_id
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM delivery.item_tombstones AS t
		USING expired AS e
		WHERE t.item_id = e.item_id
	`
	if _, err := db.Exec(opCtx, deleteTombstonesQuery, cutoff, retentionBatchSize); err != nil {
		return fmt.Errorf("delete expired item tombstones: %w", err)
	}

	const deleteQuarantineQuery = `
		WITH expired AS (
			SELECT partition, record_offset
			FROM delivery.lifecycle_quarantine
			WHERE recorded_at <= $1
			ORDER BY recorded_at, partition, record_offset
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM delivery.lifecycle_quarantine AS q
		USING expired AS e
		WHERE (q.partition, q.record_offset) = (e.partition, e.record_offset)
	`
	if _, err := db.Exec(opCtx, deleteQuarantineQuery, cutoff, retentionBatchSize); err != nil {
		return fmt.Errorf("delete expired lifecycle quarantine: %w", err)
	}
	return nil
}
