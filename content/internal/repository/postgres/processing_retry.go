package postgres

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	retryHTTPStatusOK       int16 = 200
	retryHTTPStatusAccepted int16 = 202
)

func (r *Repository) ClaimProcessingRetry(
	ctx context.Context,
	p usecase.ProcessingRetryClaim,
) (domain.ProcessingRetryReceipt, bool, error) {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return domain.ProcessingRetryReceipt{}, false, err
	}
	defer cancel()

	const query = `
		INSERT INTO content.processing_retry_receipts (
			owner_id, idempotency_key, item_id, fingerprint_version,
			request_fingerprint, created_at, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6::timestamptz, $6::timestamptz + INTERVAL '24 hours')
		ON CONFLICT (owner_id, operation, idempotency_key) DO UPDATE SET
			item_id = EXCLUDED.item_id,
			fingerprint_version = EXCLUDED.fingerprint_version,
			request_fingerprint = EXCLUDED.request_fingerprint,
			run_id = NULL,
			generation = NULL,
			outcome = NULL,
			http_status = NULL,
			created_at = EXCLUDED.created_at,
			expires_at = EXCLUDED.expires_at
		WHERE content.processing_retry_receipts.expires_at <= EXCLUDED.created_at
		RETURNING idempotency_key
	`
	var key string
	err = r.executor(ctx).QueryRow(
		ctx,
		query,
		p.OwnerID,
		p.Key,
		p.ItemID,
		p.FingerprintVersion,
		p.Fingerprint[:],
		p.Now,
	).Scan(&key)
	if err == nil {
		return domain.ProcessingRetryReceipt{}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.ProcessingRetryReceipt{}, false, fmt.Errorf("claim processing retry receipt: %w", err)
	}

	const findQuery = `
		SELECT item_id, fingerprint_version, request_fingerprint, run_id, generation, outcome
		FROM content.processing_retry_receipts
		WHERE owner_id = $1 AND operation = 'processing_retry' AND idempotency_key = $2
		FOR UPDATE
	`
	var stored processingRetryReceiptRow
	if scanErr := stored.scan(r.executor(ctx).QueryRow(ctx, findQuery, p.OwnerID, p.Key)); scanErr != nil {
		return domain.ProcessingRetryReceipt{}, false, fmt.Errorf("load processing retry receipt: %w", scanErr)
	}
	receipt, err := stored.toDomain()
	if err != nil {
		return domain.ProcessingRetryReceipt{}, false, fmt.Errorf("restore processing retry receipt: %w", err)
	}
	return receipt, false, nil
}

func (r *Repository) CompleteProcessingRetry(
	ctx context.Context,
	ownerID uuid.UUID,
	key string,
	receipt domain.ProcessingRetryReceipt,
) error {
	ctx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	if receipt.RunID == uuid.Nil() || receipt.Generation <= 0 {
		return fmt.Errorf("%w: missing retry response identity", domain.ErrInvalidProcessingState)
	}
	var status int16
	switch receipt.Outcome {
	case domain.ProcessingRetryStarted:
		status = retryHTTPStatusAccepted
	case domain.ProcessingRetryCoalesced:
		status = retryHTTPStatusOK
	default:
		return fmt.Errorf("%w: invalid retry outcome", domain.ErrInvalidProcessingState)
	}

	const query = `
		UPDATE content.processing_retry_receipts
		SET run_id = $4, generation = $5, outcome = $6, http_status = $7
		WHERE owner_id = $1 AND operation = 'processing_retry' AND idempotency_key = $2
			AND item_id = $3 AND fingerprint_version = $8 AND request_fingerprint = $9
			AND run_id IS NULL
	`
	tag, err := r.executor(ctx).Exec(
		ctx,
		query,
		ownerID,
		key,
		receipt.ItemID,
		receipt.RunID,
		receipt.Generation,
		string(receipt.Outcome),
		status,
		receipt.FingerprintVersion,
		receipt.Fingerprint[:],
	)
	if err != nil {
		return fmt.Errorf("complete processing retry receipt: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}
