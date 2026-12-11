package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) LockClientRegistrations(ctx context.Context, ownerID uuid.UUID) error {
	opCtx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return fmt.Errorf("lock client registrations: %w", err)
	}
	defer cancel()

	const query = `SELECT pg_advisory_xact_lock($1, pg_catalog.hashtext($2))`
	if _, err := r.executor(opCtx).Exec(opCtx, query, advisoryLockClientRegister, ownerID.String()); err != nil {
		return fmt.Errorf("lock client registrations: %w", err)
	}
	return nil
}

func (r *Repository) CountActiveClients(ctx context.Context, ownerID uuid.UUID) (int, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT count(*)
		FROM delivery.clients
		WHERE owner_id = $1 AND revoked_at IS NULL
	`
	var count int
	if err := r.executor(opCtx).QueryRow(opCtx, query, ownerID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active clients: %w", err)
	}
	return count, nil
}

func (r *Repository) Register(ctx context.Context, ownerID uuid.UUID, client domain.Client) error {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO delivery.clients (id, owner_id, name, registered_at)
		VALUES ($1, $2, $3, $4)
	`
	if _, err := r.executor(opCtx).Exec(opCtx, query, client.ID, ownerID, client.Name, client.RegisteredAt); err != nil {
		return fmt.Errorf("register client: %w", err)
	}
	return nil
}
