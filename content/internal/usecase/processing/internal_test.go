package processing

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

func (s *retryStore) GetProcessingItemForUpdate(
	ctx context.Context,
	id uuid.UUID,
) (domain.Item, error) {
	return s.GetForUpdate(ctx, s.item.OwnerID(), id)
}

func (s *retryStore) GetEnrichmentSnapshot(
	context.Context,
	uuid.UUID,
) (domain.EnrichmentSnapshot, error) {
	if s.snapshot == nil {
		return domain.EnrichmentSnapshot{}, usecase.ErrEnrichmentSnapshotNotFound
	}
	return *s.snapshot, nil
}

func (s *retryStore) SaveEnrichmentSnapshot(
	_ context.Context,
	snapshot domain.EnrichmentSnapshot,
) error {
	s.snapshot = &snapshot
	s.snapshotWrites++
	return nil
}

func (s *retryStore) ListProcessingStates(
	_ context.Context,
	ids []uuid.UUID,
) ([]StateRecord, error) {
	s.stateReads++
	for _, id := range ids {
		if id == s.item.ID() {
			state := s.intent.State()
			return []StateRecord{{
				ItemID:           id,
				RunID:            state.RunID,
				Generation:       state.Generation,
				State:            state.Status,
				CurrentAttemptNo: state.AttemptNo,
				Receipt:          terminalReceipt(state),
			}}, nil
		}
	}
	return nil, nil
}

func internalFixture(
	t *testing.T,
) (*retryStore, *InternalService, *Service, domain.ProcessingAttempt) {
	t.Helper()
	store, retries, _ := newRetryFixture(t)
	service := NewInternalService(store, store, store)
	service.now = retries.now
	state := store.intent.State()
	attempt := domain.ProcessingAttempt{
		ItemID:     state.ItemID,
		RunID:      state.RunID,
		Generation: state.Generation,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingExtract,
	}
	return store, service, retries, attempt
}

func usefulResult() domain.ProcessingResult {
	return domain.ProcessingResult{
		Outcome: domain.ProcessingOutcomeReady,
		Metadata: domain.EnrichmentMetadata{
			Title:  "Accepted title",
			Author: "Original author",
		},
		PlainText: "Original useful full body",
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		Limitations:      []domain.ProcessingLimitation{domain.LimitationParserError},
		ExtractorVersion: "test-v1",
	}
}

func applyCommand(attempt domain.ProcessingAttempt, result domain.ProcessingResult) ApplyCommand {
	return ApplyCommand{
		Completion: domain.ProcessingCompletion{
			Attempt:    attempt,
			ResultID:   uuid.New(),
			ResultHash: sha256.Sum256([]byte(result.PlainText + string(result.Outcome))),
			Result:     result,
		},
		CorrelationID: "apply-trace",
	}
}

func TestInternalBeginFencingAndTerminalReplay(t *testing.T) {
	t.Parallel()
	store, service, _, attempt := internalFixture(t)
	before := store.item
	first, err := service.Begin(t.Context(), attempt)
	if err != nil ||
		first.Status != BeginStarted ||
		first.Source == nil ||
		first.Source.OriginalURL != before.Source().OriginalURL ||
		store.updates != 1 {
		t.Fatal(first, err)
	}
	repeated, err := service.Begin(t.Context(), attempt)
	if err != nil || repeated.Status != BeginStarted || store.updates != 1 {
		t.Fatal("duplicate Begin wrote again", repeated, err)
	}
	stale := attempt
	stale.Token = uuid.New()
	rejected, err := service.Begin(t.Context(), stale)
	if err != nil || rejected.Status != BeginStaleAttempt || rejected.Source != nil || rejected.CurrentAttemptNo != 1 {
		t.Fatal(rejected, err)
	}
	stale.RunID = uuid.New()
	rejected, err = service.Begin(t.Context(), stale)
	if err != nil ||
		rejected.Status != BeginStaleRun ||
		rejected.Source != nil ||
		rejected.Receipt != nil ||
		rejected.CurrentAttemptNo != 0 {
		t.Fatal("stale run disclosed input", rejected, err)
	}
	attempt.Number, attempt.Token, attempt.Phase = 2, uuid.New(), domain.ProcessingDeliver
	begun, err := service.Begin(t.Context(), attempt)
	if err != nil || begun.Source != nil || begun.CurrentAttemptNo != 2 {
		t.Fatal("delivery Begin disclosed Source", begun, err)
	}
	command := applyCommand(attempt, usefulResult())
	applied, err := service.Apply(t.Context(), command)
	if err != nil ||
		applied.Decision != domain.ProcessingApplied ||
		applied.SnapshotDecision != domain.SnapshotAccepted ||
		len(store.events) != 1 ||
		store.snapshotWrites != 1 {
		t.Fatal(applied, err)
	}
	event, err := events.DecodeProcessingCompleted(store.events[0].Payload)
	if err != nil ||
		event.EventType != events.ProcessingCompletedType ||
		event.RunID != attempt.RunID ||
		event.ItemVersion != 1 ||
		event.CorrelationID != command.CorrelationID {
		t.Fatal(event, err)
	}
	updates := store.updates
	command.Completion.Attempt.Token, command.Completion.Attempt.Number = uuid.New(), 1
	replay, err := service.Apply(t.Context(), command)
	if err != nil ||
		replay.Decision != domain.ProcessingAlreadyApplied ||
		store.updates != updates ||
		len(store.events) != 1 ||
		store.snapshotWrites != 1 {
		t.Fatal("terminal replay had effects", replay, err)
	}
	completed, err := service.Begin(t.Context(), command.Completion.Attempt)
	if err != nil ||
		completed.Status != BeginCompleted ||
		completed.Source != nil ||
		completed.Receipt == nil ||
		completed.Receipt.ResultID != command.Completion.ResultID {
		t.Fatal(completed, err)
	}
	command.Completion.ResultHash[0] ^= 1
	if _, err := service.Apply(t.Context(), command); !errors.Is(err, domain.ErrProcessingResultConflict) {
		t.Fatal("conflicting hash overwrote receipt", err)
	}
	if !reflect.DeepEqual(before, store.item) {
		t.Fatal("Apply changed user-owned fields or recency")
	}
}

func TestInternalApplySnapshotSelection(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"failed", "no_body", "truncated", "new_body", "metadata_only"} {
		t.Run(scenario, func(t *testing.T) {
			store, service, retries, attempt := internalFixture(t)
			attempt.Phase = domain.ProcessingDeliver
			if _, err := service.Begin(t.Context(), attempt); err != nil {
				t.Fatal(err)
			}
			firstResult := usefulResult()
			if scenario == "metadata_only" {
				firstResult.PlainText = ""
				firstResult.Coverage.BodyAvailable = false
			}
			if _, err := service.Apply(t.Context(), applyCommand(attempt, firstResult)); err != nil {
				t.Fatal(err)
			}
			previous := *store.snapshot
			command := RetryCommand{
				OwnerID:        store.item.OwnerID(),
				ItemID:         store.item.ID(),
				IdempotencyKey: "retry",
			}
			receipt, err := retries.Retry(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			old, err := service.Apply(t.Context(), applyCommand(attempt, firstResult))
			if err != nil || old.StaleReason != StaleRun {
				t.Fatal("old generation accepted", old, err)
			}
			attempt.RunID, attempt.Generation, attempt.Token = receipt.RunID, receipt.Generation, uuid.New()
			if _, err = service.Begin(t.Context(), attempt); err != nil {
				t.Fatal(err)
			}
			incoming := usefulResult()
			incoming.Metadata = domain.EnrichmentMetadata{Title: "New title"}
			wantDecision := domain.SnapshotRetained
			switch scenario {
			case "failed":
				incoming = domain.ProcessingResult{
					Outcome:          domain.ProcessingOutcomeFailed,
					ErrorCode:        domain.ProcessingErrorFetchTimeout,
					ExtractorVersion: "test-v1",
				}
			case "no_body":
				incoming.PlainText = ""
				incoming.Coverage.BodyAvailable = false
			case "truncated":
				incoming.Coverage.TextTruncated = true
				incoming.Limitations = []domain.ProcessingLimitation{domain.LimitationTextTruncated}
			case "new_body", "metadata_only":
				incoming.PlainText = "New short useful body"
				wantDecision = domain.SnapshotAccepted
			}
			result, err := service.Apply(t.Context(), applyCommand(attempt, incoming))
			if err != nil || result.SnapshotDecision != wantDecision {
				t.Fatal(result, err)
			}
			if wantDecision == domain.SnapshotRetained {
				if !reflect.DeepEqual(previous, *store.snapshot) || store.snapshotWrites != 1 {
					t.Fatal("retained snapshot was modified")
				}
			} else if store.snapshot.Generation != 2 ||
				store.snapshot.Result.Metadata.Title != incoming.Metadata.Title ||
				store.snapshot.Result.Metadata.Author != "" ||
				store.snapshotWrites != 2 {
				t.Fatal("snapshots were merged or origin lost", store.snapshot)
			}
			if len(store.events) != 3 {
				t.Fatal("missing Apply/Retry events", len(store.events))
			}
		})
	}
}

func TestInternalApplyNoneAndActiveAttemptFencing(t *testing.T) {
	t.Parallel()
	store, service, _, attempt := internalFixture(t)
	attempt.Phase = domain.ProcessingDeliver
	if _, err := service.Begin(t.Context(), attempt); err != nil {
		t.Fatal(err)
	}
	result := domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeFailed,
		ErrorCode:        domain.ProcessingErrorFetchTimeout,
		ExtractorVersion: "test-v1",
	}
	command := applyCommand(attempt, result)
	command.Completion.Attempt.Token = uuid.New()
	stale, err := service.Apply(t.Context(), command)
	if err != nil || stale.StaleReason != StaleAttempt || len(store.events) != 0 {
		t.Fatal(stale, err)
	}
	command.Completion.Attempt = attempt
	applied, err := service.Apply(t.Context(), command)
	if err != nil || applied.SnapshotDecision != domain.SnapshotNone || store.snapshot != nil {
		t.Fatal(applied, err)
	}
	if len(store.events) != 1 {
		t.Fatal("failed run must publish exactly one completion")
	}
	event, err := events.DecodeProcessingCompleted(store.events[0].Payload)
	if err != nil || event.Outcome != "failed" || event.SnapshotDecision != "none" {
		t.Fatal("failed run used an enrichment event", event, err)
	}
	command.Completion.Attempt.ItemID = uuid.New()
	if _, applyErr := service.Apply(t.Context(), command); !errors.Is(applyErr, itemusecase.ErrItemNotFound) {
		t.Fatal("missing Item accepted", applyErr)
	}
	store.intent = domain.ProcessingIntent{}
	command.Completion.Attempt = attempt
	stale, err = service.Apply(t.Context(), command)
	if err != nil || stale.StaleReason != StaleRun {
		t.Fatal("legacy Item initialized by worker", stale, err)
	}
}

func TestInternalStatesPreserveOrderWithoutObsoleteReceipts(t *testing.T) {
	t.Parallel()
	store, service, _, attempt := internalFixture(t)
	attempt.Phase = domain.ProcessingDeliver
	if _, err := service.Begin(t.Context(), attempt); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Apply(t.Context(), applyCommand(attempt, usefulResult())); err != nil {
		t.Fatal(err)
	}
	target := Target{
		ItemID:     attempt.ItemID,
		RunID:      attempt.RunID,
		Generation: 1,
	}
	obsolete := target
	obsolete.Generation = 2
	absent := target
	absent.ItemID = uuid.New()
	targets := []Target{absent, target, obsolete, target}
	states, err := service.States(t.Context(), targets)
	if err != nil || len(states) != 4 || store.stateReads != 1 {
		t.Fatal(states, err)
	}
	for i, state := range states {
		if state.Target != targets[i] {
			t.Fatal("batch order lost")
		}
	}
	if states[0].Status != TargetNotFound ||
		states[1].Status != TargetCurrent ||
		states[2].Status != TargetObsolete ||
		states[3].Status != TargetCurrent ||
		states[1].Receipt == nil ||
		states[2].Receipt != nil ||
		states[2].CurrentAttemptNo != 0 ||
		states[2].State != "" {
		t.Fatal("obsolete batch target disclosed current receipt", states)
	}
	for _, invalid := range [][]Target{nil, make([]Target, 101), {{}}} {
		if _, err := service.States(t.Context(), invalid); !errors.Is(err, ErrInvalidRequest) || store.stateReads != 1 {
			t.Fatal("invalid batch reached storage", err)
		}
	}
}
