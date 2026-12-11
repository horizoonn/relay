package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) Insert(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
	record domain.Delivery,
) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH target AS (
			UPDATE delivery.clients
			SET last_delivery_id = $3
			WHERE owner_id = $1 AND id = $2 AND revoked_at IS NULL
			RETURNING owner_id, id
		)
		INSERT INTO delivery.deliveries (id, owner_id, target_client_id, item_id, state, created_at)
		SELECT $3, owner_id, id, $4, $5, $6
		FROM target
	`
	tag, err := r.executor(opCtx).Exec(
		opCtx,
		query,
		ownerID,
		clientID,
		record.ID,
		record.ItemID,
		string(record.State),
		record.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert delivery: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}
