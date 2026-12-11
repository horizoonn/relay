package kafka

import (
	"context"
	"encoding/json/v2"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

const maxLifecycleEventBytes = 64 << 10

type Handler struct {
	lifecycle Lifecycle
	log       *zap.Logger
}

func NewHandler(lifecycle Lifecycle, log *zap.Logger) *Handler {
	if log == nil {
		log = zap.NewNop()
	}
	return &Handler{
		lifecycle: lifecycle,
		log:       log,
	}
}

func (h *Handler) Handle(ctx context.Context, record *kgo.Record) error {
	var envelope struct {
		Type string `json:"event_type"`
	}
	if len(record.Value) <= maxLifecycleEventBytes && json.Unmarshal(record.Value, &envelope) == nil {
		switch envelope.Type {
		case events.ItemDeletedType:
			event, err := events.DecodeItemDeleted(record.Value)
			if err == nil && string(record.Key) == event.ItemID.String() {
				return h.lifecycle.ApplyDeletion(ctx, event.ItemID, event.ItemVersion, event.OccurredAt)
			}
		case events.ProcessingCompletedType:
			event, err := events.DecodeProcessingCompleted(record.Value)
			if err == nil && string(record.Key) == event.ItemID.String() {
				return nil
			}
		case events.ItemEnrichedType:
			event, err := events.DecodeItemEnriched(record.Value)
			if err == nil && string(record.Key) == event.ItemID.String() {
				return nil
			}
		}
	}
	if err := h.lifecycle.Quarantine(ctx, record.Partition, record.Offset); err != nil {
		return err
	}
	h.log.Warn(
		"delivery lifecycle record quarantined",
		zap.Int32("partition", record.Partition),
		zap.Int64("offset", record.Offset),
	)
	return nil
}
