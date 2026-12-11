package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) ListClients(ctx context.Context, ownerID uuid.UUID) ([]domain.Client, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id, name, registered_at
		FROM delivery.clients
		WHERE owner_id = $1 AND revoked_at IS NULL
		ORDER BY registered_at DESC, id DESC
	`
	rows, err := r.executor(opCtx).Query(opCtx, query, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list clients: %w", err)
	}
	defer rows.Close()

	clients := []domain.Client{}
	for rows.Next() {
		var client domain.Client
		if err := rows.Scan(&client.ID, &client.Name, &client.RegisteredAt); err != nil {
			return nil, fmt.Errorf("scan client: %w", err)
		}
		clients = append(clients, client)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate clients: %w", err)
	}
	return clients, nil
}

func (r *Repository) RequireClient(
	ctx context.Context,
	ownerID, clientID uuid.UUID,
	forUpdate bool,
) error {
	var (
		opCtx  context.Context
		cancel context.CancelFunc
		err    error
	)
	if forUpdate {
		opCtx, cancel, err = r.txWithTimeout(ctx)
		if err != nil {
			return fmt.Errorf("require client: %w", err)
		}
	} else {
		opCtx, cancel = r.withTimeout(ctx)
	}
	defer cancel()

	query := `
		SELECT id
		FROM delivery.clients
		WHERE owner_id = $1 AND id = $2 AND revoked_at IS NULL
	`
	if forUpdate {
		query += " FOR UPDATE"
	}
	var id uuid.UUID
	if err := found(r.executor(opCtx).QueryRow(opCtx, query, ownerID, clientID).Scan(&id)); err != nil {
		return fmt.Errorf("require client: %w", err)
	}
	return nil
}
