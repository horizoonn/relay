package postgres

import (
	"context"
	"fmt"

	"github.com/horizoonn/relay/identity/internal/usecase/email"
)

func (r *Repository) CreateEmailJob(ctx context.Context, job email.MailJob) error {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		INSERT INTO identity.email_jobs (id, encrypted_payload, created_at, expires_at, available_at)
		VALUES ($1, $2, $3, $4, $3)
	`
	if _, err := r.executor(ctx).Exec(
		ctx,
		query,
		job.ID,
		job.EncryptedPayload,
		job.CreatedAt,
		job.ExpiresAt,
	); err != nil {
		return fmt.Errorf("create email job: %w", err)
	}
	return nil
}
