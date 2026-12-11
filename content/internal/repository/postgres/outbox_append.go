package postgres

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"

	"github.com/horizoonn/relay/content/internal/usecase"
)

func (r *Repository) AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	if !jsontext.Value(event.Payload).IsValid() {
		return errors.New("invalid outbox JSON payload")
	}

	const query = `
		INSERT INTO content.outbox (
			event_id, event_type, aggregate_id, event_version, payload, created_at, next_attempt_at
		) VALUES ($1, $2, $3, $4, $5, $6, $6)
	`
	_, err := r.executor(ctx).Exec(
		ctx,
		query,
		event.EventID,
		event.EventType,
		event.AggregateID,
		event.EventVersion,
		event.Payload,
		event.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("append outbox event: %w", err)
	}
	return nil
}
