package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) PendingSnapshot(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
) (domain.PendingSnapshot, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT c.last_delivery_id, COALESCE(
			(
				SELECT d.id
				FROM delivery.deliveries AS d
				WHERE d.id = c.last_delivery_id AND d.owner_id = c.owner_id
				  AND d.target_client_id = c.id AND d.state = 'pending'
			),
			(
				SELECT d.id
				FROM delivery.deliveries AS d
				WHERE d.owner_id = c.owner_id AND d.target_client_id = c.id AND d.state = 'pending'
				ORDER BY d.created_at DESC, d.id DESC
				LIMIT 1
			)
		)
		FROM delivery.clients AS c
		WHERE c.owner_id = $1 AND c.id = $2 AND c.revoked_at IS NULL
	`
	var insertion, hint *uuid.UUID
	if err := r.executor(opCtx).QueryRow(opCtx, query, ownerID, clientID).Scan(&insertion, &hint); err != nil {
		return domain.PendingSnapshot{}, fmt.Errorf("load pending snapshot: %w", found(err))
	}

	var snapshot domain.PendingSnapshot
	if insertion != nil {
		snapshot.LastInsertion = *insertion
	}
	if hint != nil {
		snapshot.DeliveryID = *hint
	}
	return snapshot, nil
}
