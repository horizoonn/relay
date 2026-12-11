package worker

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/processing/internal/observability"
	"github.com/horizoonn/relay/processing/internal/usecase/reconciliation"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

const reconciliationInterval = 30 * time.Second

type Reconciliation interface {
	Pass(ctx context.Context, now time.Time) (reconciliation.Stats, error)
}

type Reconciler struct {
	service Reconciliation
	metrics *observability.Metrics
	log     *zap.Logger
}

func NewReconciler(
	service Reconciliation,
	metrics *observability.Metrics,
	log *zap.Logger,
) *Reconciler {
	return &Reconciler{
		service: service,
		metrics: metrics,
		log:     log,
	}
}

func (w *Reconciler) Run(ctx context.Context) {
	for ctx.Err() == nil {
		stats, err := w.service.Pass(ctx, time.Now().UTC())
		if ctx.Err() != nil {
			return
		}
		w.metrics.ObserveReconciliation("scanned", stats.Scanned)
		w.metrics.ObserveReconciliation("replaced", stats.Replaced)
		w.metrics.ObserveReconciliation("completed", stats.Completed)
		w.metrics.ObserveReconciliation("cancelled", stats.Cancelled)
		w.metrics.ObserveReconciliation("failure", stats.Failures)
		if err != nil {
			w.metrics.ObserveReconciliation("pass_error", 1)
		}
		fields := []zap.Field{
			zap.Int("scanned", stats.Scanned),
			zap.Int("replaced", stats.Replaced),
			zap.Int("completed", stats.Completed),
			zap.Int("cancelled", stats.Cancelled),
			zap.Int("failures", stats.Failures),
		}
		switch {
		case err != nil:
			fields = append(fields, zap.String("reason", reconciliationReason(err)))
			fields = append(fields, logger.ErrorFields(err)...)
			w.log.Warn("Processing reconciliation interrupted", fields...)
		case stats.Failures > 0:
			w.log.Warn("Processing reconciliation needs attention", fields...)
		default:
			w.log.Info("Processing reconciliation pass", fields...)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(reconciliationInterval):
		}
	}
}

func reconciliationReason(err error) string {
	switch {
	case errors.Is(err, workflow.ErrContentConfiguration):
		return "content_configuration"
	case errors.Is(err, workflow.ErrContentUnavailable):
		return "content_unavailable"
	case errors.Is(err, reconciliation.ErrInvalidStates):
		return "invalid_states"
	default:
		return "internal_error"
	}
}
