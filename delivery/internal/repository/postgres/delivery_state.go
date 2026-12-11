package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) LockDelivery(
	ctx context.Context,
	ownerID, clientID, deliveryID uuid.UUID,
) (domain.Delivery, error) {
	opCtx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.Delivery{}, fmt.Errorf("lock delivery: %w", err)
	}
	defer cancel()

	const query = `
		SELECT id, item_id, state, created_at
		FROM delivery.deliveries
		WHERE owner_id = $1 AND target_client_id = $2 AND id = $3
		FOR UPDATE
	`
	var row domain.Delivery
	err = r.executor(opCtx).QueryRow(opCtx, query, ownerID, clientID, deliveryID).
		Scan(&row.ID, &row.ItemID, &row.State, &row.CreatedAt)
	if err != nil {
		return domain.Delivery{}, fmt.Errorf("lock delivery: %w", found(err))
	}
	return row, nil
}

func (r *Repository) SetState(
	ctx context.Context,
	deliveryID uuid.UUID,
	state domain.State,
	now time.Time,
) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE delivery.deliveries
		SET state = $2,
		    received_at = CASE WHEN $2 = 'received' THEN $3 ELSE received_at END,
		    dismissed_at = CASE WHEN $2 = 'dismissed' THEN $3 ELSE dismissed_at END
		WHERE id = $1
	`
	if _, err := r.executor(opCtx).Exec(opCtx, query, deliveryID, string(state), now); err != nil {
		return fmt.Errorf("update delivery state: %w", err)
	}
	return nil
}
