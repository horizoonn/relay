package workflow

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const (
	extractNotStartedRetry = time.Second
	maxFetchRetryAfter     = 5 * time.Minute
	firstFetchRetryDelay   = time.Second
	nextFetchRetryDelay    = 5 * time.Second
)

func (s *Service) extract(
	ctx context.Context,
	work Work,
	run domain.Run,
	attempt domain.Attempt,
	source string,
) (Result, error) {
	if source == "" {
		return Result{}, ErrInvalidResponse
	}
	started := false
	err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		var startErr error
		started, startErr = tx.StartOperation(ctx, attempt)
		return startErr
	})
	if errors.Is(err, domain.ErrFetchBudgetExhausted) {
		return Result{}, s.save(ctx, work, attempt, domain.RecoveryFailureResult())
	}
	if err != nil {
		return Result{}, err
	}
	if !started {
		return Result{RetryAfter: extractNotStartedRetry}, nil
	}
	document, err := s.fetchDocument(ctx, source)
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if err != nil {
		failure, ok := errors.AsType[*domain.FetchError](err)
		if !ok {
			return Result{}, ErrInvalidResponse
		}
		if failure.Retryable && run.FetchAttempts()+1 < domain.MaxFetchAttempts {
			retryAfter := max(fetchDelay(run.FetchAttempts()), min(failure.RetryAfter, maxFetchRetryAfter))
			return Result{RetryAfter: retryAfter}, nil
		}
		return Result{}, s.save(ctx, work, attempt, failed(failure.Code))
	}
	result, err := s.parseDocument(ctx, document.FinalURL, document.HTML)
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if errors.Is(err, domain.ErrParserTimeout) {
		return Result{}, s.save(ctx, work, attempt, failed(domain.ErrorParserTimeout))
	}
	if err != nil {
		if run.FetchAttempts()+1 < domain.MaxFetchAttempts {
			return Result{RetryAfter: fetchDelay(run.FetchAttempts())}, nil
		}
		saveErr := s.save(ctx, work, attempt, failed(domain.ErrorParserError))
		return Result{ParserFailureExhausted: saveErr == nil}, saveErr
	}
	if err := result.Validate(); err != nil {
		return Result{}, ErrInvalidResponse
	}
	return Result{}, s.save(ctx, work, attempt, result)
}

func (s *Service) fetchDocument(ctx context.Context, source string) (domain.WebDocument, error) {
	finish := s.metrics.StartOperation("fetch")
	outcome := "panic"
	defer func() { finish(outcome) }()
	document, err := s.fetch.Fetch(ctx, source)
	outcome = classifyFailure(ctx, err)
	if fetchErr, ok := errors.AsType[*domain.FetchError](err); ctx.Err() == nil && ok && fetchErr.Code.Valid() {
		outcome = string(fetchErr.Code)
	}
	return document, err
}

func (s *Service) parseDocument(ctx context.Context, finalURL string, html []byte) (domain.Result, error) {
	finish := s.metrics.StartOperation("parser")
	outcome := "panic"
	defer func() { finish(outcome) }()
	result, err := s.parser.Parse(ctx, finalURL, html)
	outcome = classifyFailure(ctx, err)
	switch {
	case err == nil && result.Outcome == domain.OutcomeReady:
		outcome = "ready"
	case err == nil && result.Outcome == domain.OutcomeFailed:
		outcome = "failed"
	case err == nil:
		outcome = "invalid_result"
	case errors.Is(err, domain.ErrParserTimeout):
		outcome = "timeout"
	case ctx.Err() == nil:
		outcome = "parser_error"
	}
	return result, err
}

func (s *Service) save(
	ctx context.Context,
	work Work,
	attempt domain.Attempt,
	result domain.Result,
) error {
	if err := result.Validate(); err != nil {
		return err
	}
	id := uuid.New()
	return s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		if _, err := tx.SaveResult(ctx, attempt, id, result, s.now().UTC()); err != nil {
			return err
		}
		job, err := tx.InsertDelivery(ctx, work.RunID)
		if err != nil {
			return err
		}
		if err := tx.BindDeliveryJob(ctx, attempt, job); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, work.RunID, work.Phase, work.Execution)
	})
}

func failed(code domain.ErrorCode) domain.Result {
	return domain.Result{
		Outcome:          domain.OutcomeFailed,
		ErrorCode:        code,
		ExtractorVersion: "relay-worker-v1",
	}
}

func fetchDelay(previous int) time.Duration {
	if previous == 0 {
		return firstFetchRetryDelay
	}
	return nextFetchRetryDelay
}
