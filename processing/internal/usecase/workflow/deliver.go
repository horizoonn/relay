package workflow

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const (
	deliverNotStartedRetry   = 2 * time.Second
	deliverStaleAttemptRetry = 2 * time.Second
	baseDeliveryDelay        = 2 * time.Second
	baseRejectionDelay       = 30 * time.Second
	maxDeliveryDelay         = 60 * time.Second
	maxDeliveryDelayExponent = 5
)

func (s *Service) deliver(
	ctx context.Context,
	work Work,
	run domain.Run,
	attempt domain.Attempt,
	target domain.Target,
) (Result, error) {
	var stored domain.StoredResult
	started := false
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		var txErr error
		started, txErr = tx.StartOperation(ctx, attempt)
		if txErr != nil || !started {
			return txErr
		}
		stored, txErr = tx.GetResult(ctx, work.RunID)
		return txErr
	})
	if err != nil {
		if errors.Is(err, domain.ErrCorruptResult) {
			s.log.Error(
				"corrupt stored processing result",
				zap.String("run_id", work.RunID.String()),
				zap.String("reason", "corrupt_result"),
			)
			s.metrics.ObserveError("deliver", "corrupt_result")
		}
		return Result{}, err
	}
	if !started {
		return Result{RetryAfter: deliverNotStartedRetry}, nil
	}
	outcome, err := s.apply(ctx, target, attempt, stored)
	if errors.Is(err, ErrTargetNotFound) {
		return Result{}, s.cancel(ctx, run)
	}
	if errors.Is(err, ErrResultRejected) {
		s.log.Error(
			"content rejected processing result",
			zap.String("run_id", work.RunID.String()),
			zap.String("reason", "result_rejected"),
		)
		s.metrics.ObserveRejection()
		return s.rejectResult(ctx, attempt)
	}
	if err != nil {
		return Result{RetryAfter: deliveryDelay(run.DeliveryAttempts())}, err
	}
	switch outcome {
	case ApplyAccepted:
		return Result{}, s.acknowledge(ctx, work, attempt, domain.Receipt{
			ID:      stored.ID,
			Hash:    stored.Hash,
			Outcome: stored.Result.Outcome,
		})
	case ApplyObsolete:
		return Result{}, s.cancel(ctx, run)
	case ApplyStaleAttempt:
		return Result{RetryAfter: deliverStaleAttemptRetry}, nil
	default:
		return Result{}, ErrInvalidResponse
	}
}

func (s *Service) rejectResult(ctx context.Context, attempt domain.Attempt) (Result, error) {
	var count int
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		var recordErr error
		count, recordErr = tx.RecordResultRejection(ctx, attempt)
		return recordErr
	})
	if err != nil {
		return Result{RetryAfter: baseRejectionDelay}, err
	}
	if count >= domain.MaxResultRejections {
		return Result{}, domain.ErrResultQuarantined
	}
	return Result{RetryAfter: baseRejectionDelay << (count - 1)}, ErrResultRejected
}

func (s *Service) apply(
	ctx context.Context,
	target domain.Target,
	attempt domain.Attempt,
	result domain.StoredResult,
) (ApplyStatus, error) {
	finish := s.metrics.StartOperation("apply")
	outcome := "panic"
	defer func() { finish(outcome) }()
	status, err := s.content.Apply(ctx, target, attempt, result)
	outcome = classifyFailure(ctx, err)
	if err == nil {
		switch status {
		case ApplyAccepted:
			outcome = "accepted"
		case ApplyObsolete:
			outcome = "obsolete"
		case ApplyStaleAttempt:
			outcome = "stale"
		default:
			outcome = "invalid_response"
		}
	}
	return status, err
}

func deliveryDelay(previous int64) time.Duration {
	exponent := min(max(previous, 0), maxDeliveryDelayExponent)
	return min(maxDeliveryDelay, baseDeliveryDelay*time.Duration(1<<exponent))
}
