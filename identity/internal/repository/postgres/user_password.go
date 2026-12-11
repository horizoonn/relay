package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func (r *Repository) GetUserByEmailWithPasswordHash(
	ctx context.Context,
	address string,
) (domain.User, string, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT u.id, u.email, u.email_verified_at, u.state, u.created_at, u.updated_at, p.password_hash
		FROM identity.users u
		JOIN identity.password_credentials p ON p.user_id = u.id
		WHERE u.email = $1
	`
	return scanUserWithPassword(r.executor(ctx).QueryRow(ctx, query, address), "get password credentials")
}

func (r *Repository) GetUserWithPasswordForUpdate(
	ctx context.Context,
	id uuid.UUID,
) (domain.User, string, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.User{}, "", fmt.Errorf("lock password credentials: %w", err)
	}
	defer cancel()

	const query = `
		SELECT u.id, u.email, u.email_verified_at, u.state, u.created_at, u.updated_at, p.password_hash
		FROM identity.users u
		JOIN identity.password_credentials p ON p.user_id = u.id
		WHERE u.id = $1
		FOR UPDATE OF u
	`
	return scanUserWithPassword(r.executor(ctx).QueryRow(ctx, query, id), "lock password credentials")
}

func (r *Repository) GetPasswordUpdatedAt(ctx context.Context, id uuid.UUID) (time.Time, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT updated_at
		FROM identity.password_credentials
		WHERE user_id = $1
	`
	var at time.Time
	err := r.executor(ctx).QueryRow(ctx, query, id).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, domain.ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("get password change time: %w", err)
	}
	return at, nil
}

func (r *Repository) RehashUserPassword(ctx context.Context, id uuid.UUID, hash string) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.password_credentials
		SET password_hash = $2
		WHERE user_id = $1
	`
	result, err := r.executor(ctx).Exec(ctx, query, id, hash)
	if err != nil {
		return fmt.Errorf("rehash password: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (r *Repository) UpdateUserPasswordHash(
	ctx context.Context,
	id uuid.UUID,
	hash string,
	now time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.password_credentials
		SET password_hash = $2, updated_at = $3
		WHERE user_id = $1
	`
	result, err := r.executor(ctx).Exec(ctx, query, id, hash, now)
	if err != nil {
		return fmt.Errorf("update password hash: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}
