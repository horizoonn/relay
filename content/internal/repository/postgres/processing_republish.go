package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

func (r *Repository) ListDueRepublish(
	ctx context.Context,
	cutoff time.Time,
	limit int,
) ([]republish.Target, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid republish batch limit")
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT item_id, run_id, generation
		FROM content.item_processing AS p
		WHERE state IN ('pending', 'processing')
			AND GREATEST(requested_at, last_republished_at) <= $1
			AND NOT EXISTS (
				SELECT 1 FROM content.outbox o
				WHERE o.aggregate_id = p.item_id AND o.event_type = $3
					AND o.published_at IS NULL AND o.quarantined_at IS NULL
					AND o.payload->>'run_id' = p.run_id::text
					AND o.payload->>'generation' = p.generation::text
			)
		ORDER BY GREATEST(requested_at, last_republished_at), item_id
		LIMIT $2
	`
	rows, err := r.executor(ctx).Query(ctx, query, cutoff, limit, events.ProcessingRequestedType)
	if err != nil {
		return nil, fmt.Errorf("list due republish targets: %w", err)
	}
	defer rows.Close()

	targets := make([]republish.Target, 0, limit)
	for rows.Next() {
		var target republish.Target
		if err = rows.Scan(&target.ItemID, &target.RunID, &target.Generation); err != nil {
			return nil, fmt.Errorf("scan republish target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate republish targets: %w", err)
	}
	return targets, nil
}

func (r *Repository) LockRepublishItem(ctx context.Context, id uuid.UUID) (int64, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return 0, err
	}
	defer cancel()

	const query = `SELECT event_version FROM content.items WHERE id = $1 FOR UPDATE`
	var version int64
	err = r.executor(ctx).QueryRow(ctx, query, id).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, republish.ErrItemGone
	}
	if err != nil {
		return 0, fmt.Errorf("lock republish item: %w", err)
	}
	return version, nil
}

func (r *Repository) ClaimRepublish(
	ctx context.Context,
	target republish.Target,
	cutoff, now time.Time,
) (bool, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return false, err
	}
	defer cancel()

	const query = `
		UPDATE content.item_processing
		SET last_republished_at = $5
		WHERE item_id = $1 AND run_id = $2 AND generation = $3
			AND state IN ('pending', 'processing')
			AND GREATEST(requested_at, last_republished_at) <= $4
	`
	tag, err := r.executor(ctx).Exec(
		ctx,
		query,
		target.ItemID,
		target.RunID,
		target.Generation,
		cutoff,
		now,
	)
	if err != nil {
		return false, fmt.Errorf("claim republish target: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
