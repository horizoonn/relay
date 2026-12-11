package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/usecase/email"
)

type Repository struct {
	executor         platformpg.ExecutorFunc
	operationTimeout time.Duration
}

func NewRepository(executor platformpg.ExecutorFunc, timeout time.Duration) *Repository {
	return &Repository{
		executor:         executor,
		operationTimeout: timeout,
	}
}

func (r *Repository) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, r.operationTimeout)
}

func (r *Repository) txWithTimeout(
	ctx context.Context,
) (context.Context, context.CancelFunc, error) {
	if err := platformpg.RequireTransaction(ctx, r.executor); err != nil {
		return nil, nil, err
	}
	opCtx, cancel := r.withTimeout(ctx)
	return opCtx, cancel, nil
}

func scanUser(row pgx.Row, action string) (domain.User, error) {
	var user domain.User
	if err := row.Scan(
		&user.ID,
		&user.Email,
		&user.EmailVerifiedAt,
		&user.State,
		&user.CreatedAt,
		&user.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, domain.ErrNotFound
		}
		return domain.User{}, fmt.Errorf("%s: %w", action, err)
	}
	if err := user.Validate(); err != nil {
		return domain.User{}, fmt.Errorf("restore user (%s): %w", action, err)
	}
	return user, nil
}

func scanUserWithPassword(row pgx.Row, action string) (domain.User, string, error) {
	var (
		user domain.User
		hash string
	)
	if err := row.Scan(
		&user.ID,
		&user.Email,
		&user.EmailVerifiedAt,
		&user.State,
		&user.CreatedAt,
		&user.UpdatedAt,
		&hash,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, "", domain.ErrNotFound
		}
		return domain.User{}, "", fmt.Errorf("%s: %w", action, err)
	}
	if err := user.Validate(); err != nil {
		return domain.User{}, "", fmt.Errorf("restore password credential user (%s): %w", action, err)
	}
	return user, hash, nil
}

func scanSession(row pgx.Row, action string) (domain.Session, error) {
	var (
		sess     domain.Session
		csrfHash []byte
	)
	if err := row.Scan(
		&sess.ID,
		&sess.UserID,
		&csrfHash,
		&sess.CreatedAt,
		&sess.AuthenticatedAt,
		&sess.LastSeenAt,
		&sess.ExpiresAt,
		&sess.RevokedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Session{}, domain.ErrNotFound
		}
		return domain.Session{}, fmt.Errorf("%s: %w", action, err)
	}
	if len(csrfHash) != len(sess.CSRFHash) {
		return domain.Session{}, fmt.Errorf("restore session (%s): %w", action, domain.ErrInvalidSession)
	}
	copy(sess.CSRFHash[:], csrfHash)
	if err := sess.Validate(); err != nil {
		return domain.Session{}, fmt.Errorf("restore session (%s): %w", action, err)
	}
	return sess, nil
}

func scanRefreshCredential(row pgx.Row) (domain.RefreshCredential, error) {
	var (
		cred      domain.RefreshCredential
		tokenHash []byte
	)
	if err := row.Scan(
		&tokenHash,
		&cred.SessionID,
		&cred.Generation,
		&cred.CreatedAt,
		&cred.ExpiresAt,
		&cred.UsedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RefreshCredential{}, domain.ErrNotFound
		}
		return domain.RefreshCredential{}, fmt.Errorf("get refresh credential: %w", err)
	}
	if len(tokenHash) != len(cred.TokenHash) {
		return domain.RefreshCredential{}, fmt.Errorf("restore refresh credential: %w", domain.ErrInvalidRefreshCredential)
	}
	copy(cred.TokenHash[:], tokenHash)
	if err := cred.Validate(); err != nil {
		return domain.RefreshCredential{}, fmt.Errorf("restore refresh credential: %w", err)
	}
	return cred, nil
}

func scanEmailJob(row pgx.Row) (email.MailJob, error) {
	var (
		job            email.MailJob
		preparedUserID *uuid.UUID
	)
	if err := row.Scan(
		&job.ID,
		&job.EncryptedPayload,
		&preparedUserID,
		&job.CreatedAt,
		&job.ExpiresAt,
		&job.LeaseToken,
		&job.Attempts,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return email.MailJob{}, domain.ErrNotFound
		}
		return email.MailJob{}, fmt.Errorf("claim email job: %w", err)
	}
	if preparedUserID != nil {
		job.PreparedUserID = *preparedUserID
	}
	return job, nil
}
