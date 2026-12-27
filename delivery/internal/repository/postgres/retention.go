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

func (r *Repository) DeleteExpiredHistory(ctx context.Context, cutoff time.Time) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	db := r.executor(opCtx)
	const deleteHistory = `
		WITH expired AS (
			SELECT d.id
			FROM delivery.deliveries d
			WHERE d.state IN ('dismissed', 'cancelled')
				AND COALESCE(d.dismissed_at, d.cancelled_at) <= $1
				AND NOT EXISTS (SELECT 1 FROM delivery.send_receipts r WHERE r.delivery_id = d.id)
			ORDER BY COALESCE(d.dismissed_at, d.cancelled_at), d.id
			LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM delivery.deliveries d USING expired e WHERE d.id = e.id
	`
	if _, err := db.Exec(opCtx, deleteHistory, cutoff, retentionBatchSize); err != nil {
		return fmt.Errorf("delete terminal deliveries: %w", err)
	}

	const deleteReceived = `
		WITH expired AS (
			SELECT d.id
			FROM delivery.clients c
			JOIN delivery.deliveries d ON (d.owner_id, d.target_client_id) = (c.owner_id, c.id)
			WHERE c.revoked_at <= $1 AND d.state = 'received'
				AND NOT EXISTS (SELECT 1 FROM delivery.send_receipts r WHERE r.delivery_id = d.id)
			ORDER BY c.revoked_at, c.id, d.id
			LIMIT $2 FOR UPDATE OF d SKIP LOCKED
		)
		DELETE FROM delivery.deliveries d USING expired e WHERE d.id = e.id
	`
	if _, err := db.Exec(opCtx, deleteReceived, cutoff, retentionBatchSize); err != nil {
		return fmt.Errorf("delete received deliveries for revoked clients: %w", err)
	}

	const deleteClients = `
		WITH expired AS (
			SELECT c.id
			FROM delivery.clients c
			WHERE c.revoked_at <= $1 AND NOT EXISTS (
				SELECT 1 FROM delivery.deliveries d
				WHERE (d.owner_id, d.target_client_id) = (c.owner_id, c.id)
			)
			ORDER BY c.revoked_at, c.id
			LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM delivery.clients c USING expired e WHERE c.id = e.id
	`
	if _, err := db.Exec(opCtx, deleteClients, cutoff, retentionBatchSize); err != nil {
		return fmt.Errorf("delete revoked clients: %w", err)
	}
	return nil
}
