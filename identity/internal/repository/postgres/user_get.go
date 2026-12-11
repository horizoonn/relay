package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func (r *Repository) GetUserByID(ctx context.Context, id uuid.UUID) (domain.User, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id, email, email_verified_at, state, created_at, updated_at
		FROM identity.users
		WHERE id = $1
	`
	return scanUser(r.executor(ctx).QueryRow(ctx, query, id), "get user")
}

func (r *Repository) GetUserByEmail(ctx context.Context, address string) (domain.User, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id, email, email_verified_at, state, created_at, updated_at
		FROM identity.users
		WHERE email = $1
	`
	return scanUser(r.executor(ctx).QueryRow(ctx, query, address), "get user by email")
}

func (r *Repository) GetUserForUpdate(ctx context.Context, id uuid.UUID) (domain.User, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.User{}, fmt.Errorf("lock user: %w", err)
	}
	defer cancel()

	const query = `
		SELECT id, email, email_verified_at, state, created_at, updated_at
		FROM identity.users
		WHERE id = $1
		FOR UPDATE
	`
	return scanUser(r.executor(ctx).QueryRow(ctx, query, id), "lock user")
}

func (r *Repository) GetUserForUpdateByEmail(
	ctx context.Context,
	address string,
) (domain.User, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.User{}, fmt.Errorf("lock user by email: %w", err)
	}
	defer cancel()

	const query = `
		SELECT id, email, email_verified_at, state, created_at, updated_at
		FROM identity.users
		WHERE email = $1
		FOR UPDATE
	`
	return scanUser(r.executor(ctx).QueryRow(ctx, query, address), "lock user by email")
}
