package usecase

import (
	"encoding/json/v2"
	"fmt"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

type OutboxEvent struct {
	EventID       uuid.UUID
	EventType     string
	AggregateID   uuid.UUID
	EventVersion  int64
	Payload       []byte
	CreatedAt     time.Time
	Attempts      int32
	NextAttemptAt time.Time
}

type ItemTombstone struct {
	ItemID            uuid.UUID
	DeletedGeneration int64
	EventVersion      int64
	DeletedAt         time.Time
}

type validatableEvent interface {
	Validate() error
}

func MarshalOutboxEvent(
	eventID uuid.UUID,
	eventType string,
	aggregateID uuid.UUID,
	version int64,
	now time.Time,
	event validatableEvent,
) (OutboxEvent, error) {
	if err := event.Validate(); err != nil {
		return OutboxEvent{}, fmt.Errorf("validate outbox event: %w", err)
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return OutboxEvent{}, fmt.Errorf("encode outbox event: %w", err)
	}
	return OutboxEvent{
		EventID:      eventID,
		EventType:    eventType,
		AggregateID:  aggregateID,
		EventVersion: version,
		Payload:      payload,
		CreatedAt:    now,
	}, nil
}

func NewProcessingRequestedOutbox(
	eventID, itemID, runID uuid.UUID,
	generation, version int64,
	correlationID string,
	now time.Time,
) (OutboxEvent, error) {
	if correlationID == "" {
		correlationID = eventID.String()
	}
	event := events.ProcessingRequested{
		EventID:       eventID,
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		OccurredAt:    now,
		ItemID:        itemID,
		ItemVersion:   version,
		CorrelationID: correlationID,
		RunID:         runID,
		Generation:    generation,
		Operation:     "extract_web",
	}
	return MarshalOutboxEvent(eventID, event.EventType, itemID, version, now, event)
}
