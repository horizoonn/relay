package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) Inbox(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
	after *domain.Cursor,
	limit int,
) ([]domain.Delivery, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	query := `
		SELECT id, item_id, state, created_at
		FROM delivery.deliveries
		WHERE owner_id = $1 AND target_client_id = $2 AND state IN ('pending', 'received')
	`
	args := []any{ownerID, clientID, limit}
	if after != nil {
		query += " AND (created_at, id) < ($4, $5)"
		args = append(args, after.CreatedAt, after.ID)
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT $3"

	rows, err := r.executor(opCtx).Query(opCtx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list delivery inbox: %w", err)
	}
	defer rows.Close()

	var deliveries []domain.Delivery
	for rows.Next() {
		var row domain.Delivery
		if err := rows.Scan(&row.ID, &row.ItemID, &row.State, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan delivery inbox row: %w", err)
		}
		deliveries = append(deliveries, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate delivery inbox: %w", err)
	}
	return deliveries, nil
}
