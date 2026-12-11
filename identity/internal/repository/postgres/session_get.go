package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

func (r *Repository) GetSession(
	ctx context.Context,
	userID, sessionID uuid.UUID,
) (domain.Session, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT id, user_id, csrf_hash, created_at, authenticated_at, last_seen_at, expires_at, revoked_at
		FROM identity.sessions
		WHERE user_id = $1 AND id = $2
	`
	return scanSession(r.executor(ctx).QueryRow(ctx, query, userID, sessionID), "get session")
}

func (r *Repository) GetSessionForUpdate(
	ctx context.Context,
	userID, sessionID uuid.UUID,
) (domain.Session, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.Session{}, fmt.Errorf("lock session: %w", err)
	}
	defer cancel()

	const query = `
		SELECT id, user_id, csrf_hash, created_at, authenticated_at, last_seen_at, expires_at, revoked_at
		FROM identity.sessions
		WHERE user_id = $1 AND id = $2
		FOR UPDATE
	`
	return scanSession(r.executor(ctx).QueryRow(ctx, query, userID, sessionID), "lock session")
}

func (r *Repository) GetSessionByRefreshHash(
	ctx context.Context,
	hash [32]byte,
) (domain.Session, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT s.id, s.user_id, s.csrf_hash, s.created_at, s.authenticated_at,
			s.last_seen_at, s.expires_at, s.revoked_at
		FROM identity.sessions s
		JOIN identity.refresh_credentials c ON c.session_id = s.id
		WHERE c.token_hash = $1
	`
	return scanSession(r.executor(ctx).QueryRow(ctx, query, hash[:]), "get session by refresh credential")
}
