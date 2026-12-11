package processing

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

type RetryCommand struct {
	OwnerID        uuid.UUID
	ItemID         uuid.UUID
	IdempotencyKey string
	CorrelationID  string
}

func (s *Service) Retry(
	ctx context.Context,
	command RetryCommand,
) (domain.ProcessingRetryReceipt, error) {
	if err := ctx.Err(); err != nil {
		return domain.ProcessingRetryReceipt{}, err
	}
	if command.OwnerID == uuid.Nil() || command.ItemID == uuid.Nil() || !usecase.ValidIdempotencyKey(command.IdempotencyKey) {
		return domain.ProcessingRetryReceipt{}, ErrInvalidRequest
	}
	var result domain.ProcessingRetryReceipt
	err := s.transactor.WithinTransaction(ctx, func(ctx context.Context) error {
		var err error
		result, err = s.retryInTransaction(ctx, command)
		return err
	})
	if err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("retry processing transaction: %w", err)
	}
	return result, nil
}

func (s *Service) retryInTransaction(
	ctx context.Context,
	command RetryCommand,
) (domain.ProcessingRetryReceipt, error) {
	item, err := s.items.GetForUpdate(ctx, command.OwnerID, command.ItemID)
	if err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("lock Retry item: %w", err)
	}
	if item.OwnerID() != command.OwnerID || item.ID() != command.ItemID {
		return domain.ProcessingRetryReceipt{}, itemusecase.ErrItemNotFound
	}
	now := s.now().UTC()
	if now.IsZero() {
		return domain.ProcessingRetryReceipt{}, ErrInvalidRequest
	}
	fingerprint := sha256.Sum256([]byte("processing_retry/v1:" + command.ItemID.String()))
	receipt, claimed, err := s.repository.ClaimProcessingRetry(ctx, usecase.ProcessingRetryClaim{
		OwnerID:            command.OwnerID,
		Key:                command.IdempotencyKey,
		ItemID:             command.ItemID,
		FingerprintVersion: 1,
		Fingerprint:        fingerprint,
		Now:                now,
	})
	if err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("claim Retry key: %w", err)
	}
	if !claimed {
		if validateErr := validateReplayedRetryReceipt(receipt, command.ItemID, fingerprint); validateErr != nil {
			return domain.ProcessingRetryReceipt{}, validateErr
		}
		return receipt, nil
	}
	if item.Source().Type != domain.SourceURL {
		return domain.ProcessingRetryReceipt{}, ErrNotSupported
	}
	intent, err := s.repository.GetProcessingIntentForUpdate(ctx, item.ID())
	if errors.Is(err, usecase.ErrProcessingIntentNotFound) {
		return domain.ProcessingRetryReceipt{}, ErrNotInitialized
	}
	if err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("lock Retry intent: %w", err)
	}
	decision, err := intent.Retry(s.newID(), now)
	if err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("retry intent: %w", err)
	}
	if decision == domain.ProcessingRetryReject {
		return domain.ProcessingRetryReceipt{}, ErrRetryNotAllowed
	}
	outcome := domain.ProcessingRetryCoalesced
	if decision == domain.ProcessingRetryStart {
		if err := s.repository.UpdateProcessingIntent(ctx, intent); err != nil {
			return domain.ProcessingRetryReceipt{}, fmt.Errorf("persist Retry intent: %w", err)
		}
		if err := s.requestProcessing(ctx, command, intent, now); err != nil {
			return domain.ProcessingRetryReceipt{}, err
		}
		outcome = domain.ProcessingRetryStarted
	}
	state := intent.State()
	receipt = domain.ProcessingRetryReceipt{
		ItemID:             item.ID(),
		FingerprintVersion: 1,
		Fingerprint:        fingerprint,
		RunID:              state.RunID,
		Generation:         state.Generation,
		Outcome:            outcome,
	}
	if err := s.repository.CompleteProcessingRetry(ctx, command.OwnerID, command.IdempotencyKey, receipt); err != nil {
		return domain.ProcessingRetryReceipt{}, fmt.Errorf("complete Retry receipt: %w", err)
	}
	return receipt, nil
}

func validateReplayedRetryReceipt(
	receipt domain.ProcessingRetryReceipt,
	itemID uuid.UUID,
	fingerprint [32]byte,
) error {
	if receipt.FingerprintVersion != 1 {
		return fmt.Errorf("unsupported Retry fingerprint version %d", receipt.FingerprintVersion)
	}
	if receipt.ItemID != itemID || receipt.Fingerprint != fingerprint {
		return ErrIdempotencyKeyReused
	}
	validOutcome := receipt.Outcome == domain.ProcessingRetryStarted || receipt.Outcome == domain.ProcessingRetryCoalesced
	if receipt.RunID == uuid.Nil() || receipt.Generation <= 0 || !validOutcome {
		return errors.New("incomplete Retry idempotency receipt")
	}
	return nil
}

func (s *Service) requestProcessing(
	ctx context.Context,
	command RetryCommand,
	intent domain.ProcessingIntent,
	now time.Time,
) error {
	version, err := s.repository.NextItemEventVersion(ctx, command.OwnerID, command.ItemID)
	if err != nil {
		return fmt.Errorf("increment Retry event version: %w", err)
	}
	state := intent.State()
	outboxEvent, err := usecase.NewProcessingRequestedOutbox(
		s.newID(),
		command.ItemID,
		state.RunID,
		state.Generation,
		version,
		command.CorrelationID,
		now,
	)
	if err != nil {
		return fmt.Errorf("build Retry event: %w", err)
	}
	if err := s.repository.AppendOutbox(ctx, outboxEvent); err != nil {
		return fmt.Errorf("append Retry event: %w", err)
	}
	return nil
}
