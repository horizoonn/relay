package postgres

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/usecase/email"
)

func (r *Repository) ClaimEmailJob(ctx context.Context, now time.Time) (email.MailJob, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		WITH candidate AS (
			SELECT id
			FROM identity.email_jobs
			WHERE available_at <= $1
			AND (lease_until IS NULL OR lease_until <= clock_timestamp())
			ORDER BY available_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE identity.email_jobs j
		SET lease_token = $2, lease_until = clock_timestamp() + interval '30 seconds', attempts = j.attempts + 1
		FROM candidate c
		WHERE j.id = c.id
		RETURNING j.id, j.encrypted_payload, j.prepared_user_id,
			j.created_at, j.expires_at, j.lease_token, j.attempts
	`
	return scanEmailJob(r.executor(ctx).QueryRow(ctx, query, now, uuid.NewV7()))
}
