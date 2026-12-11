package processing

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func (s *InternalService) lockIntent(
	ctx context.Context,
	itemID uuid.UUID,
) (domain.Item, *domain.ProcessingIntent, error) {
	item, err := s.items.GetProcessingItemForUpdate(ctx, itemID)
	if err != nil {
		return domain.Item{}, nil, fmt.Errorf("lock processing Item: %w", err)
	}
	intent, err := s.repository.GetProcessingIntentForUpdate(ctx, itemID)
	if errors.Is(err, usecase.ErrProcessingIntentNotFound) {
		return item, nil, nil
	}
	if err != nil {
		return domain.Item{}, nil, fmt.Errorf("lock processing intent: %w", err)
	}
	return item, &intent, nil
}

func (s *InternalService) Begin(
	ctx context.Context,
	attempt domain.ProcessingAttempt,
) (BeginResult, error) {
	if err := ctx.Err(); err != nil {
		return BeginResult{}, err
	}
	if err := attempt.Validate(); err != nil {
		return BeginResult{}, ErrInvalidRequest
	}
	var result BeginResult
	err := s.transactor.WithinTransaction(ctx, func(ctx context.Context) error {
		item, intent, err := s.lockIntent(ctx, attempt.ItemID)
		if err != nil {
			return err
		}
		if intent == nil {
			result.Status = BeginStaleRun
			return nil
		}
		before := intent.State()
		decision, err := intent.Begin(attempt, s.now().UTC())
		if errors.Is(err, domain.ErrStaleProcessingRun) {
			result.Status = BeginStaleRun
			return nil
		}
		if errors.Is(err, domain.ErrStaleProcessingAttempt) {
			result = BeginResult{
				Status:           BeginStaleAttempt,
				CurrentAttemptNo: before.AttemptNo,
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("begin processing intent: %w", err)
		}
		state := intent.State()
		result.CurrentAttemptNo = state.AttemptNo
		if decision == domain.ProcessingBeginCompleted {
			result.Status = BeginCompleted
			result.Receipt = terminalReceipt(state)
			return nil
		}
		if state.Status != before.Status || state.AttemptNo != before.AttemptNo {
			if err := s.repository.UpdateProcessingIntent(ctx, *intent); err != nil {
				return fmt.Errorf("persist Begin: %w", err)
			}
		}
		result.Status = BeginStarted
		if attempt.Phase == domain.ProcessingExtract {
			source := item.Source()
			result.Source = &source
		}
		return nil
	})
	if err != nil {
		return BeginResult{}, fmt.Errorf("Begin transaction: %w", err)
	}
	return result, nil
}
