package kafka

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
	"github.com/horizoonn/relay/processing/internal/worker"
)

const maxEventBytes = 16 << 10

var _ worker.EventHandler = (*Handler)(nil)

type IngestionService interface {
	Accept(context.Context, domain.InboxReceipt) error
}

type Handler struct {
	service IngestionService
	metrics *observability.Metrics
	log     *zap.Logger
}

func NewHandler(service IngestionService, metrics *observability.Metrics, log *zap.Logger) *Handler {
	if log == nil {
		log = zap.NewNop()
	}
	return &Handler{
		service: service,
		metrics: metrics,
		log:     log,
	}
}

func (h *Handler) Handle(ctx context.Context, r worker.Record) error {
	now := time.Now().UTC()
	receipt, ignored, err := decode(r, now)
	if err != nil {
		h.log.Error(
			"invalid Kafka event dropped",
			zap.String("topic", r.Topic),
			zap.Int32("partition", r.Partition),
			zap.Int64("offset", r.Offset),
			zap.String("reason", "invalid_event"),
		)
		h.metrics.ObserveIngestion("invalid_event")
		//nolint:nilerr // Drop and acknowledge poison Kafka records so a bad message does not stall the partition.
		return nil
	}
	if ignored {
		h.metrics.ObserveIngestion("ignored")
		return nil
	}
	err = h.service.Accept(ctx, receipt)
	if errors.Is(err, domain.ErrReceiptConflict) || errors.Is(err, domain.ErrRunConflict) {
		h.log.Error(
			"conflicting Kafka event dropped",
			zap.String("topic", r.Topic),
			zap.Int32("partition", r.Partition),
			zap.Int64("offset", r.Offset),
			zap.String("reason", "identity_conflict"),
		)
		h.metrics.ObserveIngestion("identity_conflict")
		return nil
	}
	if err != nil {
		return err
	}
	h.metrics.ObserveIngestion("success")
	return nil
}

func decode(r worker.Record, now time.Time) (domain.InboxReceipt, bool, error) {
	if len(r.Value) == 0 || len(r.Value) > maxEventBytes {
		return domain.InboxReceipt{}, false, events.ErrInvalidEvent
	}
	switch r.Topic {
	case events.ProcessingTopic:
		e, err := events.DecodeProcessingRequested(r.Value)
		if err != nil || string(r.Key) != e.ItemID.String() {
			return domain.InboxReceipt{}, false, events.ErrInvalidEvent
		}
		return domain.InboxReceipt{
			EventID:     e.EventID,
			EventType:   domain.EventProcessingRequested,
			ItemID:      e.ItemID,
			ItemVersion: e.ItemVersion,
			RunID:       e.RunID,
			Generation:  e.Generation,
			ReceivedAt:  now,
		}, false, nil
	case events.LifecycleTopic:
		if e, err := events.DecodeItemDeleted(r.Value); err == nil && string(r.Key) == e.ItemID.String() {
			return domain.InboxReceipt{
				EventID:           e.EventID,
				EventType:         domain.EventItemDeleted,
				ItemID:            e.ItemID,
				ItemVersion:       e.ItemVersion,
				DeletedGeneration: e.DeletedGeneration,
				ReceivedAt:        now,
			}, false, nil
		}
		if e, err := events.DecodeProcessingCompleted(r.Value); err == nil && string(r.Key) == e.ItemID.String() {
			return domain.InboxReceipt{}, true, nil
		}
		if e, err := events.DecodeItemEnriched(r.Value); err == nil && string(r.Key) == e.ItemID.String() {
			return domain.InboxReceipt{}, true, nil
		}
	}
	return domain.InboxReceipt{}, false, events.ErrInvalidEvent
}
