package postgres

import (
	"context"
	"fmt"
	"uuid"
)

func (r *Repository) ListActiveItemIDs(
	ctx context.Context,
	after uuid.UUID,
	limit int,
) ([]uuid.UUID, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT DISTINCT d.item_id
		FROM delivery.deliveries AS d
		JOIN delivery.clients AS c ON c.id = d.target_client_id AND c.revoked_at IS NULL
		WHERE d.state IN ('pending', 'received') AND d.item_id > $1
		ORDER BY d.item_id
		LIMIT $2
	`
	rows, err := r.executor(opCtx).Query(opCtx, query, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list active item IDs: %w", err)
	}
	defer rows.Close()

	ids := make([]uuid.UUID, 0, limit)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan active item ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active item IDs: %w", err)
	}
	return ids, nil
}
