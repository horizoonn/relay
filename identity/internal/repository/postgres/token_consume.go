package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func (r *Repository) ConsumeAccountToken(
	ctx context.Context,
	hash [32]byte,
	now time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.account_tokens
		SET used_at = $2
		WHERE token_hash = $1
		AND used_at IS NULL
		AND created_at <= $2
		AND expires_at > $2
	`
	result, err := r.executor(ctx).Exec(ctx, query, hash[:], now)
	if err != nil {
		return fmt.Errorf("mark account token used: %w", err)
	}
	if result.RowsAffected() != 1 {
		return domain.ErrNotFound
	}
	return nil
}

func (r *Repository) InvalidateResetTokens(
	ctx context.Context,
	id uuid.UUID,
	now time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.account_tokens
		SET used_at = $2
		WHERE user_id = $1
		AND purpose = 'reset_password'
		AND used_at IS NULL
	`
	if _, err := r.executor(ctx).Exec(ctx, query, id, now); err != nil {
		return fmt.Errorf("mark password reset tokens used: %w", err)
	}
	return nil
}
