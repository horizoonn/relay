package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func (r *Repository) RevokeSession(
	ctx context.Context,
	userID, sessionID uuid.UUID,
	now time.Time,
) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.sessions
		SET revoked_at = COALESCE(revoked_at, $3)
		WHERE user_id = $1 AND id = $2
	`
	result, err := r.executor(ctx).Exec(ctx, query, userID, sessionID, now)
	if err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	if result.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (r *Repository) RevokeAllSessions(ctx context.Context, userID uuid.UUID, now time.Time) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		UPDATE identity.sessions
		SET revoked_at = $2
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2
	`
	if _, err := r.executor(ctx).Exec(ctx, query, userID, now); err != nil {
		return fmt.Errorf("revoke user sessions: %w", err)
	}
	return nil
}
