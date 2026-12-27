package domain

import (
	"errors"
	"testing"
	"time"
	"uuid"
)

func TestInboxSemanticGenerationShape(t *testing.T) {
	t.Parallel()
	requested := InboxReceipt{
		EventID:     uuid.New(),
		EventType:   EventProcessingRequested,
		ItemID:      uuid.New(),
		ItemVersion: 1,
		RunID:       uuid.New(),
		Generation:  2,
		ReceivedAt:  time.Now().UTC(),
	}
	deleted := requested
	deleted.EventType, deleted.RunID, deleted.Generation, deleted.DeletedGeneration = EventItemDeleted, uuid.Nil(), 0, 2
	for _, valid := range []InboxReceipt{requested, deleted} {
		if err := valid.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, mutate := range []func(*InboxReceipt){
		func(r *InboxReceipt) { r.Generation = 0 },
		func(r *InboxReceipt) { r.Generation = -1 },
		func(r *InboxReceipt) { r.DeletedGeneration = 1 },
	} {
		invalid := requested
		mutate(&invalid)
		if !errors.Is(invalid.Validate(), ErrInvalidReceipt) {
			t.Fatal("invalid requested generation shape accepted")
		}
	}
	for _, mutate := range []func(*InboxReceipt){
		func(r *InboxReceipt) { r.DeletedGeneration = 0 },
		func(r *InboxReceipt) { r.DeletedGeneration = -1 },
		func(r *InboxReceipt) { r.Generation = 1 },
	} {
		invalid := deleted
		mutate(&invalid)
		if !errors.Is(invalid.Validate(), ErrInvalidReceipt) {
			t.Fatal("invalid deleted generation shape accepted")
		}
	}
}
