package postgres

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const MaxRetentionBatch = 100

func (r *Repository) PruneExpired(
	ctx context.Context,
	cutoff time.Time,
	limit int,
) (domain.RetentionStats, error) {
	var stats domain.RetentionStats
	err := r.WithinTransaction(ctx, func(ctx context.Context, tx *Tx) error {
		var pruneErr error
		stats, pruneErr = tx.PruneExpired(ctx, cutoff, limit)
		return pruneErr
	})
	if err != nil {
		return domain.RetentionStats{}, err
	}
	return stats, nil
}

func (t *Tx) PruneExpired(
	ctx context.Context,
	cutoff time.Time,
	limit int,
) (domain.RetentionStats, error) {
	var stats domain.RetentionStats
	if !domain.ValidRunTime(cutoff) || limit < 1 || limit > MaxRetentionBatch {
		return stats, domain.ErrInvalidRunScan
	}
	if _, err := t.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7104, 1)`); err != nil {
		return stats, err
	}
	tag, err := t.tx.Exec(
		ctx,
		`
			DELETE FROM processing.inbox
			WHERE event_id IN (
				SELECT event_id FROM processing.inbox
				WHERE received_at < $1
				ORDER BY received_at, event_id
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			)
		`,
		cutoff,
		limit,
	)
	if err != nil {
		return stats, err
	}
	stats.Inbox = tag.RowsAffected()
	rows, err := t.tx.Query(ctx, `
		SELECT item_id FROM (
			SELECT item_id FROM processing.runs r
			WHERE state IN ('completed', 'cancelled') AND completed_at < $1
				AND NOT EXISTS (SELECT 1 FROM processing.results s WHERE s.run_id = r.run_id)
			ORDER BY completed_at, run_id
			LIMIT $2
		) old_runs
		UNION
		SELECT item_id FROM (
			SELECT item_id FROM processing.cancellations c
			WHERE received_at < $1
				AND NOT EXISTS (SELECT 1 FROM processing.runs r WHERE r.item_id = c.item_id)
			ORDER BY received_at, item_id
			LIMIT $2
		) old_markers
		ORDER BY item_id
	`, cutoff, limit)
	if err != nil {
		return stats, err
	}
	var items []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return stats, err
		}
		items = append(items, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return stats, err
	}
	if len(items) == 0 {
		return stats, nil
	}
	if _, err = t.tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(7102, hashtext(id::text))
		FROM unnest($1::uuid[]) AS candidate(id)
		ORDER BY id
	`, items); err != nil {
		return stats, err
	}
	tag, err = t.tx.Exec(ctx, `
		DELETE FROM processing.runs
		WHERE run_id IN (
			SELECT run_id FROM processing.runs r
			WHERE item_id = ANY($1::uuid[]) AND state IN ('completed', 'cancelled')
				AND completed_at < $2
				AND NOT EXISTS (SELECT 1 FROM processing.results s WHERE s.run_id = r.run_id)
			ORDER BY completed_at, run_id
			LIMIT $3
		)
	`, items, cutoff, limit)
	if err != nil {
		return stats, err
	}
	stats.Runs = tag.RowsAffected()
	tag, err = t.tx.Exec(ctx, `
		DELETE FROM processing.cancellations
		WHERE item_id IN (
			SELECT item_id FROM processing.cancellations c
			WHERE item_id = ANY($1::uuid[]) AND received_at < $2
				AND NOT EXISTS (SELECT 1 FROM processing.runs r WHERE r.item_id = c.item_id)
			ORDER BY received_at, item_id
			LIMIT $3
		)
	`, items, cutoff, limit)
	if err != nil {
		return stats, err
	}
	stats.Cancellations = tag.RowsAffected()
	return stats, nil
}
