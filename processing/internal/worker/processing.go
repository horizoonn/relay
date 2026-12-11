package worker

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

const (
	staleAttemptSnooze   = time.Second
	defaultRetrySnooze   = 2 * time.Second
	maxSnoozeDelay       = 5 * time.Minute
	maxJitterCap         = time.Second
	maxQueueWorkers      = 4
	jobTimeout           = 30 * time.Second
	rescueStuckJobsAfter = 120 * time.Second
)

type Workflow interface {
	Execute(context.Context, workflow.Work) (workflow.Result, error)
}

type Extract struct {
	river.WorkerDefaults[riverqueue.ExtractArgs]
	service Workflow
	metrics *observability.Metrics
	log     *zap.Logger
}

type Deliver struct {
	river.WorkerDefaults[riverqueue.DeliverArgs]
	service Workflow
	metrics *observability.Metrics
	log     *zap.Logger
}

func (e *Extract) Work(ctx context.Context, job *river.Job[riverqueue.ExtractArgs]) error {
	if job.AttemptedAt == nil {
		return river.JobCancel(domain.ErrInvalidAttempt)
	}
	execution := domain.Execution{
		JobID:       job.ID,
		Attempt:     job.Attempt,
		AttemptedAt: *job.AttemptedAt,
	}
	if err := riverqueue.StampExecution(ctx, execution); err != nil {
		return err
	}
	result, err := e.service.Execute(ctx, workflow.Work{
		RunID:     job.Args.RunID,
		Phase:     domain.PhaseExtract,
		Execution: execution,
	})
	return finishWork(ctx, result, err, e.log, "extract", e.metrics)
}

func (e *Deliver) Work(ctx context.Context, job *river.Job[riverqueue.DeliverArgs]) error {
	if job.AttemptedAt == nil {
		return river.JobCancel(domain.ErrInvalidAttempt)
	}
	execution := domain.Execution{
		JobID:       job.ID,
		Attempt:     job.Attempt,
		AttemptedAt: *job.AttemptedAt,
	}
	if err := riverqueue.StampExecution(ctx, execution); err != nil {
		return err
	}
	result, err := e.service.Execute(ctx, workflow.Work{
		RunID:     job.Args.RunID,
		Phase:     domain.PhaseDeliver,
		Execution: execution,
	})
	return finishWork(ctx, result, err, e.log, "deliver", e.metrics)
}

func finishWork(
	ctx context.Context,
	result workflow.Result,
	err error,
	log *zap.Logger,
	phase string,
	metrics *observability.Metrics,
) error {
	if err == nil {
		if result.ParserFailureExhausted {
			log.Warn("Processing parser retries exhausted", zap.String("phase", phase), zap.String("reason", "parser_error"))
		}
		if result.RetryAfter > 0 {
			if ctx.Err() == nil {
				metrics.ObserveRetry(phase, "requested")
			}
			return river.JobSnooze(jitter(result.RetryAfter))
		}
		return nil
	}
	if ctx.Err() != nil {
		return river.JobSnooze(0)
	}
	if errors.Is(err, domain.ErrStaleExecution) ||
		errors.Is(err, domain.ErrRunCancelled) ||
		errors.Is(err, domain.ErrCorruptResult) {
		return river.JobCancel(err)
	}
	if errors.Is(err, domain.ErrStaleAttempt) {
		metrics.ObserveRetry(phase, "stale")
		return river.JobSnooze(staleAttemptSnooze)
	}
	reason := retryReason(err)
	fields := append(
		[]zap.Field{zap.String("phase", phase), zap.String("reason", reason)},
		logger.ErrorFields(err)...,
	)
	log.Warn("Processing worker retry", fields...)
	metrics.ObserveRetry(phase, reason)
	return river.JobSnooze(jitter(max(result.RetryAfter, defaultRetrySnooze)))
}

func retryReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, workflow.ErrContentConfiguration):
		return "content_configuration"
	case errors.Is(err, workflow.ErrContentUnavailable):
		return "content_unavailable"
	case errors.Is(err, workflow.ErrResultRejected):
		return "rejected"
	case errors.Is(err, workflow.ErrInvalidResponse):
		return "invalid_response"
	default:
		return "internal_error"
	}
}

func jitter(delay time.Duration) time.Duration {
	jitterWindow := min(delay/4, maxJitterCap)
	offset := time.Duration(rand.Int64N(int64(jitterWindow) + 1)) //nolint:gosec // Retry timing is not security sensitive.
	return min(maxSnoozeDelay, delay+offset)
}

func NewProcessingClient(
	pool *pgxpool.Pool,
	service Workflow,
	metrics *observability.Metrics,
	log *zap.Logger,
) (*river.Client[pgx.Tx], error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, &Extract{
		service: service,
		metrics: metrics,
		log:     log,
	})
	river.AddWorker(workers, &Deliver{
		service: service,
		metrics: metrics,
		log:     log,
	})
	return river.NewClient(riverqueue.NewExecutionDriver(pool), &river.Config{
		Schema:  riverqueue.Schema,
		Workers: workers,
		Queues: map[string]river.QueueConfig{
			"extract": {MaxWorkers: maxQueueWorkers},
			"deliver": {MaxWorkers: maxQueueWorkers},
		},
		JobTimeout:           jobTimeout,
		RescueStuckJobsAfter: rescueStuckJobsAfter,
		Logger:               slog.New(&safeRiverHandler{log: log}),
	})
}

type safeRiverHandler struct {
	log *zap.Logger
}

func (*safeRiverHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h *safeRiverHandler) Handle(_ context.Context, r slog.Record) error {
	if h.log == nil {
		return nil
	}
	if r.Level >= slog.LevelError {
		h.log.Error("River runtime error", zap.String("river_message", r.Message))
		return nil
	}
	h.log.Warn("River runtime warning", zap.String("river_message", r.Message))
	return nil
}

func (h *safeRiverHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *safeRiverHandler) WithGroup(string) slog.Handler      { return h }
