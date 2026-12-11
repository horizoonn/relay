package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/horizoonn/relay/content/internal/usecase/retention"
)

func checkRetentionBatch(before time.Time, limit int) error {
	if before.IsZero() ||
		before.UTC().Year() < 1 ||
		before.UTC().Year() > 9999 ||
		limit < 1 ||
		limit > retention.BatchSize {
		return errors.New("invalid processing retention batch")
	}
	return nil
}

func (r *Repository) DeletePublishedOutbox(
	ctx context.Context,
	before time.Time,
	limit int,
) (int64, error) {
	if err := checkRetentionBatch(before, limit); err != nil {
		return 0, err
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH expired AS (
			SELECT event_id
			FROM content.outbox
			WHERE published_at < $1
			ORDER BY published_at, event_id
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM content.outbox o
		USING expired e
		WHERE o.event_id = e.event_id
	`
	tag, err := r.executor(ctx).Exec(ctx, query, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete published outbox: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (r *Repository) DeleteExpiredItemTombstones(
	ctx context.Context,
	before time.Time,
	limit int,
) (int64, error) {
	if err := checkRetentionBatch(before, limit); err != nil {
		return 0, err
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH expired AS (
			SELECT item_id
			FROM content.item_tombstones t
			WHERE deleted_at < $1
				AND NOT EXISTS (SELECT 1 FROM content.items i WHERE i.id = t.item_id)
				AND NOT EXISTS (SELECT 1 FROM content.outbox o WHERE o.aggregate_id = t.item_id AND o.published_at IS NULL)
			ORDER BY deleted_at, item_id
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM content.item_tombstones t
		USING expired e
		WHERE t.item_id = e.item_id
	`
	tag, err := r.executor(ctx).Exec(ctx, query, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired item tombstones: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (r *Repository) DeleteExpiredRetryReceipts(
	ctx context.Context,
	before time.Time,
	limit int,
) (int64, error) {
	if err := checkRetentionBatch(before, limit); err != nil {
		return 0, err
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH expired AS (
			SELECT owner_id, operation, idempotency_key
			FROM content.processing_retry_receipts
			WHERE expires_at <= $1
			ORDER BY expires_at, owner_id, operation, idempotency_key
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM content.processing_retry_receipts r
		USING expired e
		WHERE r.owner_id = e.owner_id
			AND r.operation = e.operation
			AND r.idempotency_key = e.idempotency_key
	`
	tag, err := r.executor(ctx).Exec(ctx, query, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired retry receipts: %w", err)
	}
	return tag.RowsAffected(), nil
}
