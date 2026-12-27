package domain

import (
	"errors"
	"testing"
	"time"
	"uuid"
)

func TestRunValidation(t *testing.T) {
	t.Parallel()
	run, err := NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*Run)
	}{
		{
			name:   "nil id",
			change: func(r *Run) { r.state.ID = uuid.Nil() },
		},
		{
			name:   "nil item",
			change: func(r *Run) { r.state.ItemID = uuid.Nil() },
		},
		{
			name:   "generation",
			change: func(r *Run) { r.state.Generation = 0 },
		},
		{
			name:   "operation",
			change: func(r *Run) { r.state.Operation = "ocr" },
		},
		{
			name:   "state",
			change: func(r *Run) { r.state.State = "running" },
		},
		{
			name:   "job",
			change: func(r *Run) { r.state.ExtractJobID = -1 },
		},
		{
			name:   "delivery without result",
			change: func(r *Run) { r.state.DeliveryJobID = 1 },
		},
		{
			name:   "result pending without receipt",
			change: func(r *Run) { r.state.State = RunResultPending },
		},
		{
			name:   "completed without receipt",
			change: func(r *Run) { r.state.State = RunCompleted; r.state.CompletedAt = r.state.CreatedAt },
		},
		{
			name:   "missing time",
			change: func(r *Run) { r.state.CreatedAt = time.Time{} },
		},
		{
			name:   "time order",
			change: func(r *Run) { r.state.UpdatedAt = r.state.CreatedAt.Add(-time.Second) },
		},
		{
			name:   "terminal without time",
			change: func(r *Run) { r.state.State = RunCompleted },
		},
		{
			name:   "pending completed",
			change: func(r *Run) { r.state.CompletedAt = r.state.CreatedAt },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := run
			tc.change(&bad)
			if !errors.Is(bad.Validate(), ErrInvalidRun) {
				t.Fatal("invalid run accepted")
			}
		})
	}
	for _, state := range []RunState{RunPending, RunResultPending, RunCompleted, RunCancelled} {
		sample := run
		sample.state.State = state
		if state == RunResultPending || state == RunCompleted {
			sample.state.ResultID = uuid.New()
			sample.state.ResultOutcome = OutcomeReady
		}
		if state == RunCompleted || state == RunCancelled {
			sample.state.CompletedAt = sample.state.CreatedAt
		}
		if err := sample.Validate(); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
	}
}

func TestInboxValidation(t *testing.T) {
	t.Parallel()
	receipt := InboxReceipt{
		EventID:     uuid.New(),
		EventType:   EventProcessingRequested,
		ItemID:      uuid.New(),
		ItemVersion: 1,
		RunID:       uuid.New(),
		Generation:  1,
		ReceivedAt:  time.Now().UTC(),
	}
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	receipt.EventType = EventItemDeleted
	if !errors.Is(receipt.Validate(), ErrInvalidReceipt) {
		t.Fatal("delete with run accepted")
	}
	receipt.RunID = uuid.Nil()
	receipt.Generation = 0
	receipt.DeletedGeneration = 1
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	receipt.EventType = "unknown"
	if !errors.Is(receipt.Validate(), ErrInvalidReceipt) {
		t.Fatal("unknown event accepted")
	}
}
