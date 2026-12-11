package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) Revoke(ctx context.Context, ownerID, clientID uuid.UUID, now time.Time) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	db := r.executor(opCtx)
	const revokeQuery = `
		UPDATE delivery.clients
		SET revoked_at = $3
		WHERE owner_id = $1 AND id = $2 AND revoked_at IS NULL
	`
	tag, err := db.Exec(opCtx, revokeQuery, ownerID, clientID, now)
	if err != nil {
		return fmt.Errorf("revoke client: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}

	const cancelDeliveriesQuery = `
		WITH targets AS (
			SELECT id
			FROM delivery.deliveries
			WHERE owner_id = $1 AND target_client_id = $2 AND state = 'pending'
			ORDER BY id
			FOR UPDATE
		)
		UPDATE delivery.deliveries AS d
		SET state = 'cancelled', cancelled_at = $3
		FROM targets AS t
		WHERE d.id = t.id
	`
	if _, err := db.Exec(opCtx, cancelDeliveriesQuery, ownerID, clientID, now); err != nil {
		return fmt.Errorf("cancel revoked client deliveries: %w", err)
	}
	return nil
}
