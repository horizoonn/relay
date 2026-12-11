package postgres

import (
	"context"
	"fmt"
	"time"
)

func (r *Repository) DeleteExpiredAccountTokens(
	ctx context.Context,
	before time.Time,
	limit int,
) (int64, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH expired AS (
			SELECT token_hash
			FROM identity.account_tokens
			WHERE expires_at <= $1
			ORDER BY expires_at, token_hash
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		)
		DELETE FROM identity.account_tokens t
		USING expired e
		WHERE t.token_hash = e.token_hash
	`
	result, err := r.executor(ctx).Exec(ctx, query, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired account tokens: %w", err)
	}
	return result.RowsAffected(), nil
}
