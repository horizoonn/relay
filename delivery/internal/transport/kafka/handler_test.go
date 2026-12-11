package kafka

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"
	"uuid"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

type fakeLifecycle struct {
	deletedItem uuid.UUID
	deletedVer  int64
	quarantined int
}

func (f *fakeLifecycle) ApplyDeletion(
	_ context.Context,
	itemID uuid.UUID,
	version int64,
	_ time.Time,
) error {
	f.deletedItem = itemID
	f.deletedVer = version
	return nil
}

func (f *fakeLifecycle) Quarantine(_ context.Context, _ int32, _ int64) error {
	f.quarantined++
	return nil
}

func TestHandlerHandle(t *testing.T) {
	t.Parallel()

	itemID := uuid.New()
	now := time.Now().UTC().Truncate(time.Second)

	deletedBody, err := json.Marshal(events.ItemDeleted{
		EventID:           uuid.New(),
		EventType:         events.ItemDeletedType,
		SchemaVersion:     1,
		OccurredAt:        now,
		ItemID:            itemID,
		ItemVersion:       3,
		CorrelationID:     "req-1",
		DeletedGeneration: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("valid item deleted", func(t *testing.T) {
		t.Parallel()
		fake := &fakeLifecycle{}
		h := NewHandler(fake, zap.NewNop())
		err := h.Handle(t.Context(), &kgo.Record{
			Key:   []byte(itemID.String()),
			Value: deletedBody,
		})
		if err != nil || fake.deletedItem != itemID || fake.deletedVer != 3 || fake.quarantined != 0 {
			t.Fatalf("err=%v fake=%+v", err, fake)
		}
	})

	t.Run("key mismatch quarantined", func(t *testing.T) {
		t.Parallel()
		fake := &fakeLifecycle{}
		h := NewHandler(fake, zap.NewNop())
		err := h.Handle(t.Context(), &kgo.Record{
			Key:   []byte(uuid.New().String()),
			Value: deletedBody,
		})
		if err != nil || fake.quarantined != 1 || fake.deletedItem != uuid.Nil() {
			t.Fatalf("err=%v fake=%+v", err, fake)
		}
	})

	t.Run("poison payload quarantined", func(t *testing.T) {
		t.Parallel()
		fake := &fakeLifecycle{}
		h := NewHandler(fake, zap.NewNop())
		err := h.Handle(t.Context(), &kgo.Record{
			Key:   []byte(itemID.String()),
			Value: []byte("{"),
		})
		if err != nil || fake.quarantined != 1 {
			t.Fatalf("err=%v fake=%+v", err, fake)
		}
	})

	t.Run("oversized payload quarantined", func(t *testing.T) {
		t.Parallel()
		fake := &fakeLifecycle{}
		h := NewHandler(fake, zap.NewNop())
		oversized := make([]byte, maxLifecycleEventBytes+1)
		err := h.Handle(t.Context(), &kgo.Record{
			Key:   []byte(itemID.String()),
			Value: oversized,
		})
		if err != nil || fake.quarantined != 1 {
			t.Fatalf("err=%v fake=%+v", err, fake)
		}
	})
}
