package worker

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
)

const (
	ingestionMaxBackoffExponent = 5
	ingestionMaxBackoffDelay    = 30 * time.Second
	ingestionHandoffTimeout     = 15 * time.Second
	ingestionCommitTimeout      = 5 * time.Second
)

type Record struct {
	Topic       string
	Partition   int32
	Offset      int64
	LeaderEpoch int32
	Key         []byte
	Value       []byte
}

type Consumer interface {
	Poll(context.Context) (Record, error)
	Commit(context.Context, Record) error
	Close(context.Context)
}

type EventHandler interface {
	Handle(context.Context, Record) error
}

type Ingestion struct {
	newConsumer func() (Consumer, error)
	handler     EventHandler
	metrics     *observability.Metrics
	log         *zap.Logger
	group       string
}

func NewIngestion(
	group string,
	factory func() (Consumer, error),
	handler EventHandler,
	metrics *observability.Metrics,
	log *zap.Logger,
) *Ingestion {
	return &Ingestion{
		newConsumer: factory,
		handler:     handler,
		metrics:     metrics,
		log:         log,
		group:       group,
	}
}

func (w *Ingestion) Run(ctx context.Context) {
	attempt := 0
	for ctx.Err() == nil {
		progressed, err := w.consume(ctx)
		if ctx.Err() != nil {
			return
		}
		if progressed {
			attempt = 0
		}
		kind := "ingestion_failed"
		if errors.Is(err, domain.ErrBacklogFull) {
			kind = "backlog_full"
		}
		fields := append(
			[]zap.Field{zap.String("group", w.group), zap.String("reason", kind)},
			logger.ErrorFields(err)...,
		)
		w.log.Warn("Kafka ingestion paused", fields...)
		ceiling := min(time.Second*time.Duration(1<<min(attempt, ingestionMaxBackoffExponent)), ingestionMaxBackoffDelay)
		delay := ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)+1)) //nolint:gosec // Retry jitter is not security sensitive.
		attempt = min(attempt+1, ingestionMaxBackoffExponent)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (w *Ingestion) consume(ctx context.Context) (bool, error) {
	consumer, err := w.newConsumer()
	if err != nil {
		return false, err
	}
	defer consumer.Close(ctx)
	progressed := false
	for {
		record, err := consumer.Poll(ctx)
		if err != nil {
			return progressed, err
		}
		handoffCtx, cancel := context.WithTimeout(ctx, ingestionHandoffTimeout)
		err = w.handler.Handle(handoffCtx, record)
		if err != nil {
			w.metrics.ObserveIngestion(ingestionOutcome(handoffCtx, err))
			cancel()
			return progressed, err
		}
		cancel()
		commitCtx, cancelCommit := context.WithTimeout(ctx, ingestionCommitTimeout)
		err = consumer.Commit(commitCtx, record)
		cancelCommit()
		if err != nil {
			return progressed, err
		}
		progressed = true
	}
}

func ingestionOutcome(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, domain.ErrBacklogFull):
		return "backlog_full"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "internal_error"
	}
}
