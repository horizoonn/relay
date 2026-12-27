package outbox

import (
	"context"
	"encoding/json/v2"
	"errors"
	"testing"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type memoryOutbox struct {
	events      []usecase.OutboxEvent
	published   map[uuid.UUID]bool
	quarantined map[uuid.UUID]bool
	retries     map[uuid.UUID]time.Time
	failMark    bool
}

func newMemoryOutbox(events ...usecase.OutboxEvent) *memoryOutbox {
	return &memoryOutbox{
		events:      events,
		published:   map[uuid.UUID]bool{},
		quarantined: map[uuid.UUID]bool{},
		retries:     map[uuid.UUID]time.Time{},
	}
}

func (m *memoryOutbox) ListPendingOutbox(
	_ context.Context,
	_ time.Time,
	_ int,
) ([]usecase.OutboxEvent, error) {
	var result []usecase.OutboxEvent
	for _, e := range m.events {
		if !m.published[e.EventID] && !m.quarantined[e.EventID] {
			result = append(result, e)
		}
	}
	return result, nil
}

func (m *memoryOutbox) MarkOutboxPublished(_ context.Context, id uuid.UUID, _ time.Time) error {
	if m.failMark {
		m.failMark = false
		return errors.New("mark unavailable")
	}
	m.published[id] = true
	return nil
}

func (m *memoryOutbox) ScheduleOutboxRetry(_ context.Context, id uuid.UUID, at time.Time) error {
	m.retries[id] = at
	return nil
}

func (m *memoryOutbox) QuarantineOutbox(_ context.Context, id uuid.UUID, _ time.Time) error {
	m.quarantined[id] = true
	return nil
}
func (*memoryOutbox) OutboxStats(context.Context) (Stats, error) { return Stats{}, nil }

type publishFunc func(context.Context, Message) error

func (f publishFunc) Publish(ctx context.Context, m Message) error { return f(ctx, m) }

func requestEvent(t *testing.T) usecase.OutboxEvent {
	t.Helper()
	e := events.ProcessingRequested{
		EventID:       uuid.New(),
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		ItemID:        uuid.New(),
		ItemVersion:   1,
		OccurredAt:    time.Now().UTC(),
		CorrelationID: "request",
		RunID:         uuid.New(),
		Generation:    1,
		Operation:     "extract_web",
	}
	payload, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return usecase.OutboxEvent{
		EventID:      e.EventID,
		EventType:    e.EventType,
		AggregateID:  e.ItemID,
		EventVersion: e.ItemVersion,
		Payload:      payload,
		CreatedAt:    e.OccurredAt.Truncate(time.Microsecond),
	}
}

func TestPublishSeparatesAcknowledgedRetryAndPoison(t *testing.T) {
	t.Parallel()
	good, retry, poison := requestEvent(t), requestEvent(t), requestEvent(t)
	poison.EventVersion++
	store := newMemoryOutbox(good, retry, poison)
	calls := 0
	service := NewService(store, publishFunc(func(_ context.Context, m Message) error {
		calls++
		if m.Topic != events.ProcessingTopic {
			t.Fatal(m.Topic)
		}
		if m.Key == retry.AggregateID.String() {
			return errors.New("broker unavailable")
		}
		if m.Key != good.AggregateID.String() || string(m.Value) != string(good.Payload) {
			t.Fatal("wrong broker record")
		}
		return nil
	}))
	before := time.Now()
	if err := service.PublishBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 ||
		!store.published[good.EventID] ||
		len(store.published) != 1 ||
		!store.quarantined[poison.EventID] ||
		len(store.quarantined) != 1 {
		t.Fatal("wrong terminal publication states")
	}
	next, ok := store.retries[retry.EventID]
	if !ok || next.Before(before) || next.After(time.Now().Add(time.Minute)) {
		t.Fatal("missing bounded retry")
	}
}

func TestAcknowledgedEventReplaysAfterFailedMark(t *testing.T) {
	t.Parallel()
	event := requestEvent(t)
	store := newMemoryOutbox(event)
	store.failMark = true
	deliveries := 0
	service := NewService(store, publishFunc(func(_ context.Context, m Message) error {
		deliveries++
		if string(m.Value) != string(event.Payload) {
			t.Fatal("replay changed identity")
		}
		return nil
	}))
	if err := service.PublishBatch(t.Context()); err == nil {
		t.Fatal("expected failed mark")
	}
	if store.published[event.EventID] {
		t.Fatal("failed mark was published")
	}
	if err := service.PublishBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deliveries != 2 || !store.published[event.EventID] {
		t.Fatal("acknowledged event did not replay")
	}
}

func TestLostLeadershipStopsBatchWithoutMarkOrRetry(t *testing.T) {
	t.Parallel()
	store := newMemoryOutbox(requestEvent(t), requestEvent(t))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	service := NewService(
		store,
		publishFunc(func(
			_ context.Context,
			_ Message,
		) error {
			calls++
			cancel()
			return context.Canceled
		}),
	)
	if err := service.PublishBatch(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls != 1 || len(store.published) != 0 || len(store.retries) != 0 {
		t.Fatal("publication continued after leadership cancellation")
	}
}

func TestClosedEventRoutingAndStoredIdentity(t *testing.T) {
	t.Parallel()
	e := requestEvent(t)
	for _, mutate := range []func(*usecase.OutboxEvent){
		func(e *usecase.OutboxEvent) { e.EventID = uuid.New() },
		func(e *usecase.OutboxEvent) { e.AggregateID = uuid.New() },
		func(e *usecase.OutboxEvent) { e.CreatedAt = e.CreatedAt.Add(time.Second) },
		func(e *usecase.OutboxEvent) { e.EventType = "unknown" },
		func(e *usecase.OutboxEvent) { e.Payload = []byte(`{"private":"source"}`) },
		func(e *usecase.OutboxEvent) { e.Payload = make([]byte, MaxEventBytes+1) },
	} {
		bad := e
		mutate(&bad)
		if _, err := messageFor(bad); !errors.Is(err, events.ErrInvalidEvent) {
			t.Fatal("accepted invalid Outbox", err)
		}
	}
	envelope := events.Envelope{
		EventID:       uuid.New(),
		EventType:     events.ItemDeletedType,
		SchemaVersion: 1,
		ItemID:        uuid.New(),
		ItemVersion:   2,
		OccurredAt:    time.Now().UTC(),
		CorrelationID: "delete",
	}
	deleted := events.ItemDeleted{
		Envelope:          envelope,
		DeletedGeneration: 2,
	}
	enriched := events.ItemEnriched{
		Envelope:         envelope,
		RunID:            uuid.New(),
		Generation:       1,
		Outcome:          "ready",
		SnapshotDecision: "accepted",
	}
	enriched.EventType = events.ItemEnrichedType
	completed := events.ProcessingCompleted(enriched)
	completed.EventType = events.ProcessingCompletedType
	for _, value := range []any{deleted, enriched, completed} {
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		stored := usecase.OutboxEvent{
			EventID:      envelope.EventID,
			EventType:    envelope.EventType,
			AggregateID:  envelope.ItemID,
			EventVersion: 2,
			Payload:      payload,
			CreatedAt:    envelope.OccurredAt,
		}
		if _, ok := value.(events.ItemEnriched); ok {
			stored.EventType = events.ItemEnrichedType
		}
		if _, ok := value.(events.ProcessingCompleted); ok {
			stored.EventType = events.ProcessingCompletedType
		}
		msg, err := messageFor(stored)
		if err != nil || msg.Topic != events.LifecycleTopic || msg.Key != envelope.ItemID.String() {
			t.Fatal(msg, err)
		}
	}
	for _, attempt := range []int32{-1, 0, 1, 6, 100, 2147483647} {
		if delay := retryDelay(attempt); delay <= 0 || delay > time.Minute {
			t.Fatal("unbounded retry", attempt, delay)
		}
	}
}
