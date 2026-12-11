package kafka

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
	"github.com/horizoonn/relay/processing/internal/worker"
)

type ingestionStub struct {
	accepted []domain.InboxReceipt
	err      error
}

func (s *ingestionStub) Accept(_ context.Context, r domain.InboxReceipt) error {
	s.accepted = append(s.accepted, r)
	return s.err
}

func kafkaRecord(t *testing.T, event any, topic string, itemID uuid.UUID) worker.Record {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return worker.Record{
		Topic:     topic,
		Partition: 2,
		Offset:    17,
		Key:       []byte(itemID.String()),
		Value:     data,
	}
}

func TestRoutesClosedContractsAndDropsInvalidOrConflictingRecords(t *testing.T) {
	e := events.Envelope{
		EventID:       uuid.New(),
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		OccurredAt:    time.Now().UTC(),
		ItemID:        uuid.New(),
		ItemVersion:   1,
		CorrelationID: "capture",
	}
	requested := events.ProcessingRequested{
		Envelope:   e,
		RunID:      uuid.New(),
		Generation: 3,
		Operation:  "extract_web",
	}
	deleted := events.ItemDeleted{
		Envelope:          e,
		DeletedGeneration: 4,
	}
	deleted.EventType = events.ItemDeletedType
	enriched := events.ItemEnriched{
		Envelope:         e,
		RunID:            requested.RunID,
		Generation:       3,
		Outcome:          "ready",
		SnapshotDecision: "accepted",
	}
	enriched.EventType = events.ItemEnrichedType
	completed := events.ProcessingCompleted(enriched)
	completed.EventType = events.ProcessingCompletedType

	metrics := observability.New(func(context.Context) (observability.Stats, error) {
		return observability.Stats{}, nil
	})
	s := &ingestionStub{}
	h := NewHandler(s, metrics, zap.NewNop())
	for _, record := range []worker.Record{
		kafkaRecord(t, requested, events.ProcessingTopic, e.ItemID),
		kafkaRecord(t, deleted, events.LifecycleTopic, e.ItemID),
		kafkaRecord(t, enriched, events.LifecycleTopic, e.ItemID),
		kafkaRecord(t, completed, events.LifecycleTopic, e.ItemID),
	} {
		if err := h.Handle(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.accepted) != 2 ||
		s.accepted[0].RunID != requested.RunID ||
		s.accepted[1].DeletedGeneration != 4 {
		t.Fatal("wrong durable handoff")
	}
	for _, record := range []worker.Record{
		kafkaRecord(t, requested, events.LifecycleTopic, e.ItemID),
		kafkaRecord(t, requested, events.ProcessingTopic, uuid.New()),
		kafkaRecord(t, enriched, events.ProcessingTopic, e.ItemID),
		{
			Topic:     events.ProcessingTopic,
			Partition: 2,
			Offset:    18,
			Value:     []byte(`{"source":"https://private"}`),
		},
		{
			Topic:     events.ProcessingTopic,
			Partition: 2,
			Offset:    19,
			Value:     make([]byte, maxEventBytes+1),
		},
	} {
		if err := h.Handle(t.Context(), record); err != nil {
			t.Fatal("poison record stalled partition:", err)
		}
	}
	if len(s.accepted) != 2 {
		t.Fatal("poison was accepted")
	}

	s.err = domain.ErrRunConflict
	if err := h.Handle(t.Context(), kafkaRecord(t, requested, events.ProcessingTopic, e.ItemID)); err != nil {
		t.Fatal("identity conflict stalled partition:", err)
	}

	s.err = domain.ErrBacklogFull
	if err := h.Handle(t.Context(), kafkaRecord(t, requested, events.ProcessingTopic, e.ItemID)); !errors.Is(err, domain.ErrBacklogFull) {
		t.Fatalf("backlog error swallowed: %v", err)
	}

	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`relay_processing_ingestion_total{outcome="success"} 2`,
		`relay_processing_ingestion_total{outcome="ignored"} 2`,
		`relay_processing_ingestion_total{outcome="invalid_event"} 5`,
		`relay_processing_ingestion_total{outcome="identity_conflict"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in:\n%s", want, body)
		}
	}
}
