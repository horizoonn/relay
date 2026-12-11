package contentv1

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"
)

const (
	ProcessingRequestedType = "content.processing.requested.v1"
	ProcessingCompletedType = "content.processing.completed.v1"
	ItemEnrichedType        = "content.item.enriched.v1"
	ItemDeletedType         = "content.item.deleted.v1"
	ProcessingTopic         = "relay.content.processing.v1"
	LifecycleTopic          = "relay.content.lifecycle.v1"
)

var ErrInvalidEvent = errors.New("invalid Content event")

type Envelope struct {
	EventID       uuid.UUID `json:"event_id"`
	EventType     string    `json:"event_type"`
	SchemaVersion int       `json:"schema_version"`
	OccurredAt    time.Time `json:"occurred_at"`
	ItemID        uuid.UUID `json:"item_id"`
	ItemVersion   int64     `json:"item_version"`
	CorrelationID string    `json:"correlation_id"`
}

func (e Envelope) valid(eventType string) bool {
	return e.EventID != uuid.Nil() && e.ItemID != uuid.Nil() && e.EventType == eventType &&
		e.SchemaVersion == 1 && !e.OccurredAt.IsZero() && e.ItemVersion > 0 &&
		len(e.CorrelationID) > 0 && len(e.CorrelationID) <= 128 && utf8.ValidString(e.CorrelationID) &&
		!strings.ContainsAny(e.CorrelationID, "\r\n\x00")
}

type ProcessingRequested struct {
	Envelope
	RunID      uuid.UUID `json:"run_id"`
	Generation int64     `json:"generation"`
	Operation  string    `json:"operation"`
}

func (e ProcessingRequested) Validate() error {
	if !e.valid(ProcessingRequestedType) || e.RunID == uuid.Nil() || e.Generation <= 0 || e.Operation != "extract_web" {
		return ErrInvalidEvent
	}
	return nil
}

type ProcessingCompleted struct {
	Envelope
	RunID            uuid.UUID `json:"run_id"`
	Generation       int64     `json:"generation"`
	Outcome          string    `json:"outcome"`
	SnapshotDecision string    `json:"snapshot_decision"`
}

func (e ProcessingCompleted) Validate() error {
	if !e.valid(ProcessingCompletedType) || e.RunID == uuid.Nil() || e.Generation <= 0 {
		return ErrInvalidEvent
	}
	return validateCompletion(e.Outcome, e.SnapshotDecision)
}

// ItemEnriched is the legacy terminal-outcome contract. Keep decoding/publishing
// stored v1 messages while producers emit ProcessingCompleted.
type ItemEnriched ProcessingCompleted

func (e ItemEnriched) Validate() error {
	if !e.valid(ItemEnrichedType) || e.RunID == uuid.Nil() || e.Generation <= 0 {
		return ErrInvalidEvent
	}
	return validateCompletion(e.Outcome, e.SnapshotDecision)
}

func validateCompletion(outcome, decision string) error {
	if (outcome == "ready" && (decision == "accepted" || decision == "retained")) ||
		(outcome == "failed" && (decision == "retained" || decision == "none")) {
		return nil
	}
	return ErrInvalidEvent
}

type ItemDeleted struct {
	Envelope
	DeletedGeneration int64 `json:"deleted_generation"`
}

func (e ItemDeleted) Validate() error {
	if !e.valid(ItemDeletedType) || e.DeletedGeneration <= 0 {
		return ErrInvalidEvent
	}
	return nil
}

var forbiddenEventFields = map[string]struct{}{
	"url":           {},
	"original_url":  {},
	"source_text":   {},
	"plain_text":    {},
	"owner_id":      {},
	"email":         {},
	"password":      {},
	"credentials":   {},
	"token":         {},
	"authorization": {},
	"cookie":        {},
}

func rejectForbiddenFields(data []byte) error {
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(data, &raw); err != nil {
		return ErrInvalidEvent
	}
	for key := range raw {
		if _, forbidden := forbiddenEventFields[strings.ToLower(key)]; forbidden {
			return ErrInvalidEvent
		}
	}
	return nil
}

type validatableEvent interface {
	Validate() error
}

func decodeEvent[T validatableEvent](data []byte) (T, error) {
	var zero T
	if err := rejectForbiddenFields(data); err != nil {
		return zero, err
	}
	var event T
	if err := json.Unmarshal(data, &event); err != nil {
		return zero, ErrInvalidEvent
	}
	if err := event.Validate(); err != nil {
		return zero, err
	}
	return event, nil
}

func DecodeProcessingRequested(data []byte) (ProcessingRequested, error) {
	return decodeEvent[ProcessingRequested](data)
}

func DecodeItemEnriched(data []byte) (ItemEnriched, error) {
	return decodeEvent[ItemEnriched](data)
}

func DecodeProcessingCompleted(data []byte) (ProcessingCompleted, error) {
	return decodeEvent[ProcessingCompleted](data)
}

func DecodeItemDeleted(data []byte) (ItemDeleted, error) {
	return decodeEvent[ItemDeleted](data)
}
