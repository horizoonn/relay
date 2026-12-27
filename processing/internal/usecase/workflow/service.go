package workflow

import (
	"context"
	"errors"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
)

const (
	executeTimeout = 15 * time.Second
	maxBeginRounds = 2
)

type Service struct {
	store   Store
	content Content
	fetch   Fetcher
	parser  Parser
	metrics *observability.Metrics
	log     *zap.Logger
	now     func() time.Time
}

func NewService(
	store Store,
	content Content,
	fetch Fetcher,
	parser Parser,
	metrics *observability.Metrics,
	log *zap.Logger,
) *Service {
	if log == nil {
		log = zap.NewNop()
	}
	return &Service{
		store:   store,
		content: content,
		fetch:   fetch,
		parser:  parser,
		metrics: metrics,
		log:     log,
		now:     time.Now,
	}
}

func (s *Service) Execute(ctx context.Context, work Work) (Result, error) {
	phase := "unknown"
	switch work.Phase {
	case domain.PhaseExtract:
		phase = "extract"
	case domain.PhaseDeliver:
		phase = "deliver"
	}
	finish := s.metrics.StartOperation(phase)
	outcome := "panic"
	defer func() { finish(outcome) }()

	result, err := s.execute(ctx, work)
	outcome = classifyFailure(ctx, err)
	if err == nil && result.ParserFailureExhausted {
		outcome = "parser_retries_exhausted"
	}
	if ctx.Err() == nil && err == nil && result.RetryAfter > 0 {
		outcome = "retry"
	}
	return result, err
}

func (s *Service) execute(ctx context.Context, work Work) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, executeTimeout)
	defer cancel()
	if work.RunID == uuid.Nil() ||
		work.Execution.Validate() != nil ||
		(work.Phase != domain.PhaseExtract && work.Phase != domain.PhaseDeliver) {
		return Result{}, domain.ErrInvalidAttempt
	}
	run, attempt, err := s.reserve(ctx, work)
	if err != nil {
		return Result{}, err
	}
	if attempt.Number == 0 {
		return Result{}, nil
	}
	target := run.Target()
	for range maxBeginRounds {
		begun, err := s.begin(ctx, target, attempt)
		if errors.Is(err, ErrTargetNotFound) {
			return Result{}, s.cancel(ctx, run)
		}
		if errors.Is(err, ErrContentUnavailable) {
			return Result{RetryAfter: deliveryDelay(attempt.Number - 1)}, err
		}
		if err != nil {
			return Result{}, err
		}
		switch begun.Status {
		case BeginObsolete:
			return Result{}, s.cancel(ctx, run)
		case BeginCompleted:
			return Result{}, s.acknowledge(ctx, work, attempt, begun.Receipt)
		case BeginStaleAttempt:
			err = s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
				var reserveErr error
				run, attempt, reserveErr = tx.ReserveAttempt(
					ctx,
					work.RunID,
					work.Phase,
					work.Execution,
					begun.CurrentAttempt,
				)
				return reserveErr
			})
			if err != nil {
				return Result{}, err
			}
			continue
		case BeginStarted:
			if work.Phase == domain.PhaseExtract {
				return s.extract(ctx, work, run, attempt, begun.OriginalURL)
			}
			return s.deliver(ctx, work, run, attempt, target)
		default:
			return Result{}, ErrInvalidResponse
		}
	}
	return Result{}, ErrContentUnavailable
}

func (s *Service) begin(
	ctx context.Context,
	target domain.Target,
	attempt domain.Attempt,
) (BeginResult, error) {
	finish := s.metrics.StartOperation("begin")
	outcome := "panic"
	defer func() { finish(outcome) }()
	result, err := s.content.Begin(ctx, target, attempt)
	outcome = classifyFailure(ctx, err)
	if err == nil {
		switch result.Status {
		case BeginStarted:
			outcome = "started"
		case BeginCompleted:
			outcome = "already_completed"
		case BeginObsolete:
			outcome = "obsolete"
		case BeginStaleAttempt:
			outcome = "stale"
		default:
			outcome = "invalid_response"
		}
	}
	return result, err
}

func (s *Service) cancel(ctx context.Context, run domain.Run) error {
	return s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		if _, err := tx.CancelRun(ctx, run.ID(), s.now().UTC()); err != nil {
			return err
		}
		for _, ref := range []struct {
			phase domain.Phase
			id    int64
		}{
			{domain.PhaseExtract, run.ExtractJobID()},
			{domain.PhaseDeliver, run.DeliveryJobID()},
		} {
			if ref.id > 0 {
				if err := tx.CancelJob(ctx, run.ID(), ref.phase, ref.id); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) acknowledge(
	ctx context.Context,
	work Work,
	attempt domain.Attempt,
	receipt domain.Receipt,
) error {
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		if err := tx.CompleteAcknowledged(ctx, attempt, receipt, s.now().UTC()); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, work.RunID, work.Phase, work.Execution)
	})
	if errors.Is(err, domain.ErrResultConflict) {
		s.log.Error(
			"conflicting terminal processing receipt",
			zap.String("run_id", work.RunID.String()),
			zap.String("reason", "result_conflict"),
		)
		s.metrics.ObserveError("workflow", "result_conflict")
	}
	return err
}

func (s *Service) reserve(ctx context.Context, work Work) (domain.Run, domain.Attempt, error) {
	var run domain.Run
	var attempt domain.Attempt
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		var err error
		run, err = tx.GetRun(ctx, work.RunID)
		if err != nil {
			return err
		}
		if run.State() == domain.RunCompleted || run.State() == domain.RunCancelled {
			return nil
		}
		if work.Phase == domain.PhaseExtract && run.State() == domain.RunResultPending {
			return nil
		}
		run, attempt, err = tx.ReserveAttempt(ctx, work.RunID, work.Phase, work.Execution, 0)
		return err
	})
	return run, attempt, err
}

func classifyFailure(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrContentUnavailable):
		return "content_unavailable"
	case errors.Is(err, ErrContentConfiguration):
		return "content_configuration"
	case errors.Is(err, ErrTargetNotFound):
		return "not_found"
	case errors.Is(err, domain.ErrResultQuarantined):
		return "quarantined"
	case errors.Is(err, ErrResultRejected):
		return "rejected"
	case errors.Is(err, ErrInvalidResponse):
		return "invalid_response"
	case errors.Is(err, domain.ErrCorruptResult):
		return "corrupt_result"
	case errors.Is(err, domain.ErrStaleExecution), errors.Is(err, domain.ErrStaleAttempt), errors.Is(err, domain.ErrRunCancelled):
		return "stale"
	default:
		return "internal_error"
	}
}
