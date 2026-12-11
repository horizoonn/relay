package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

func (r *Repository) ListPendingOutbox(
	ctx context.Context,
	now time.Time,
	limit int,
) ([]usecase.OutboxEvent, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	if limit <= 0 {
		return nil, errors.New("outbox batch limit must be positive")
	}

	const query = `
		SELECT event_id, event_type, aggregate_id, event_version, payload,
			created_at, attempts, next_attempt_at
		FROM content.outbox
		WHERE published_at IS NULL AND quarantined_at IS NULL AND next_attempt_at <= $1
		ORDER BY next_attempt_at, created_at, event_id
		LIMIT $2
	`
	rows, err := r.executor(ctx).Query(ctx, query, now, limit)
	if err != nil {
		return nil, fmt.Errorf("query pending outbox: %w", err)
	}
	defer rows.Close()

	events := make([]usecase.OutboxEvent, 0, limit)
	for rows.Next() {
		var event usecase.OutboxEvent
		if err := rows.Scan(
			&event.EventID,
			&event.EventType,
			&event.AggregateID,
			&event.EventVersion,
			&event.Payload,
			&event.CreatedAt,
			&event.Attempts,
			&event.NextAttemptAt,
		); err != nil {
			return nil, fmt.Errorf("scan outbox event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pending outbox: %w", err)
	}
	return events, nil
}

func (r *Repository) MarkOutboxPublished(
	ctx context.Context,
	eventID uuid.UUID,
	now time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.outbox
		SET published_at = $2
		WHERE event_id = $1 AND published_at IS NULL AND quarantined_at IS NULL
	`
	if _, err := r.executor(ctx).Exec(ctx, query, eventID, now); err != nil {
		return fmt.Errorf("mark outbox published: %w", err)
	}
	return nil
}

func (r *Repository) ScheduleOutboxRetry(
	ctx context.Context,
	eventID uuid.UUID,
	next time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.outbox
		SET attempts = LEAST(attempts::bigint + 1, 2147483647)::integer,
			next_attempt_at = $2
		WHERE event_id = $1 AND published_at IS NULL AND quarantined_at IS NULL
	`
	tag, err := r.executor(ctx).Exec(ctx, query, eventID, next)
	if err != nil {
		return fmt.Errorf("schedule outbox retry: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func (r *Repository) QuarantineOutbox(ctx context.Context, id uuid.UUID, at time.Time) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE content.outbox
		SET quarantined_at = $2, quarantine_reason = 'invalid_event'
		WHERE event_id = $1 AND published_at IS NULL AND quarantined_at IS NULL
	`
	tag, err := r.executor(ctx).Exec(ctx, query, id, at)
	if err != nil {
		return fmt.Errorf("quarantine outbox event: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func (r *Repository) OutboxStats(ctx context.Context) (outbox.Stats, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT count(*) FILTER (WHERE quarantined_at IS NULL),
			count(*) FILTER (WHERE quarantined_at IS NOT NULL),
			min(created_at) FILTER (WHERE quarantined_at IS NULL)
		FROM content.outbox
		WHERE published_at IS NULL
	`
	var stats outbox.Stats
	var oldest pgtype.Timestamptz
	if err := r.executor(ctx).QueryRow(ctx, query).Scan(&stats.Pending, &stats.Quarantined, &oldest); err != nil {
		return outbox.Stats{}, fmt.Errorf("read outbox stats: %w", err)
	}
	if oldest.Valid {
		stats.OldestPendingAt = oldest.Time
	}
	return stats, nil
}
