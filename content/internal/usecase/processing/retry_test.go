package processing

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

type retryStore struct {
	snapshot       *domain.EnrichmentSnapshot
	updates        int
	snapshotWrites int
	stateReads     int
	item           domain.Item
	intent         domain.ProcessingIntent
	receipts       map[string]domain.ProcessingRetryReceipt
	events         []usecase.OutboxEvent
	version        int64
	claims         int
}

func (s *retryStore) GetForUpdate(_ context.Context, owner, id uuid.UUID) (domain.Item, error) {
	if s.item.ID() != id || s.item.OwnerID() != owner {
		return domain.Item{}, itemusecase.ErrItemNotFound
	}
	return s.item, nil
}

func (s *retryStore) WithinTransaction(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (s *retryStore) GetProcessingIntentForUpdate(
	context.Context,
	uuid.UUID,
) (domain.ProcessingIntent, error) {
	if s.intent.State().RunID == uuid.Nil() {
		return domain.ProcessingIntent{}, usecase.ErrProcessingIntentNotFound
	}
	return s.intent, nil
}

func (s *retryStore) UpdateProcessingIntent(
	_ context.Context,
	intent domain.ProcessingIntent,
) error {
	s.intent = intent
	s.updates++
	return nil
}

func (s *retryStore) ClaimProcessingRetry(
	_ context.Context,
	p usecase.ProcessingRetryClaim,
) (domain.ProcessingRetryReceipt, bool, error) {
	s.claims++
	receipt, exists := s.receipts[p.Key]
	return receipt, !exists, nil
}

func (s *retryStore) CompleteProcessingRetry(
	_ context.Context,
	_ uuid.UUID,
	key string,
	receipt domain.ProcessingRetryReceipt,
) error {
	s.receipts[key] = receipt
	return nil
}

func (s *retryStore) NextItemEventVersion(context.Context, uuid.UUID, uuid.UUID) (int64, error) {
	s.version++
	return s.version, nil
}

func (s *retryStore) AppendOutbox(_ context.Context, event usecase.OutboxEvent) error {
	s.events = append(s.events, event)
	return nil
}

func newRetryFixture(t *testing.T) (*retryStore, *Service, RetryCommand) {
	t.Helper()
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	source, err := domain.NewURLSource("https://example.com/private?secret=value")
	if err != nil {
		t.Fatal(err)
	}
	item, err := domain.NewItem(uuid.New(), uuid.New(), source, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := domain.NewProcessingIntent(item.ID(), uuid.New(), now)
	if err != nil {
		t.Fatal(err)
	}
	store := &retryStore{
		item:     item,
		intent:   intent,
		receipts: make(map[string]domain.ProcessingRetryReceipt),
	}
	service := NewService(store, store, store)
	service.now = func() time.Time { return now.Add(time.Hour) }
	return store, service, RetryCommand{
		OwnerID:        item.OwnerID(),
		ItemID:         item.ID(),
		IdempotencyKey: "retry",
		CorrelationID:  "retry-request",
	}
}

func finishRetryIntent(t *testing.T, intent *domain.ProcessingIntent, failed, limited bool) {
	t.Helper()
	state := intent.State()
	attempt := domain.ProcessingAttempt{
		ItemID:     state.ItemID,
		RunID:      state.RunID,
		Generation: state.Generation,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingDeliver,
	}
	if _, err := intent.Begin(attempt, state.RequestedAt); err != nil {
		t.Fatal(err)
	}
	result := domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeReady,
		Metadata:         domain.EnrichmentMetadata{Title: "Accepted title"},
		Coverage:         domain.EnrichmentCoverage{MetadataAvailable: true},
		ExtractorVersion: "test-v1",
	}
	if failed {
		result = domain.ProcessingResult{
			Outcome:          domain.ProcessingOutcomeFailed,
			ErrorCode:        domain.ProcessingErrorFetchTimeout,
			ExtractorVersion: "test-v1",
		}
	}
	if limited {
		result.Limitations = []domain.ProcessingLimitation{domain.LimitationParserError}
	}
	if _, err := intent.ApplyResult(domain.ProcessingCompletion{
		Attempt:  attempt,
		ResultID: uuid.New(),
		Result:   result,
	}, nil, state.RequestedAt); err != nil {
		t.Fatal(err)
	}
}

func TestRetryEligibilityAndEvents(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "processing", "failed", "limited", "ready", "legacy", "text"} {
		t.Run(status, func(t *testing.T) {
			store, service, command := newRetryFixture(t)
			before := store.intent.State()
			var wantErr error
			wantOutcome := domain.ProcessingRetryCoalesced
			switch status {
			case "processing":
				if _, err := store.intent.Begin(domain.ProcessingAttempt{
					ItemID:     command.ItemID,
					RunID:      before.RunID,
					Generation: 1,
					Number:     1,
					Token:      uuid.New(),
					Phase:      domain.ProcessingExtract,
				}, service.now()); err != nil {
					t.Fatal(err)
				}
			case "failed", "limited", "ready":
				finishRetryIntent(t, &store.intent, status == "failed", status == "limited")
				wantOutcome = domain.ProcessingRetryStarted
				if status == "ready" {
					wantErr = ErrRetryNotAllowed
				}
			case "legacy":
				store.intent = domain.ProcessingIntent{}
				wantErr = ErrNotInitialized
			case "text":
				source, err := domain.NewTextSource("text")
				if err != nil {
					t.Fatal(err)
				}
				store.item, err = domain.NewItem(command.ItemID, command.OwnerID, source, service.now())
				if err != nil {
					t.Fatal(err)
				}
				wantErr = ErrNotSupported
			}
			previous := store.item
			receipt, err := service.Retry(t.Context(), command)
			if wantErr != nil {
				if !errors.Is(err, wantErr) || len(store.events) != 0 || len(store.receipts) != 0 {
					t.Fatalf("error=%v, events=%d, receipts=%d", err, len(store.events), len(store.receipts))
				}
				return
			}
			if err != nil || receipt.Outcome != wantOutcome || receipt.ItemID != command.ItemID {
				t.Fatal(receipt, err)
			}
			if !reflect.DeepEqual(previous, store.item) {
				t.Fatal("Retry changed user fields or capture ordering")
			}
			if wantOutcome == domain.ProcessingRetryStarted {
				state := store.intent.State()
				if receipt.RunID == before.RunID ||
					receipt.Generation != 2 ||
					state.Status != domain.ProcessingPending ||
					state.Outcome != "" ||
					state.ErrorCode != "" ||
					len(state.Limitations) != 0 ||
					store.version != 1 ||
					len(store.events) != 1 {
					t.Fatal("Retry did not replace only the current run", state)
				}
				event, err := events.DecodeProcessingRequested(store.events[0].Payload)
				if err != nil ||
					event.RunID != receipt.RunID ||
					event.Generation != 2 ||
					event.CorrelationID != command.CorrelationID ||
					strings.Contains(string(store.events[0].Payload), "secret") {
					t.Fatal("invalid or sensitive event", event, err)
				}
			} else if receipt.RunID != before.RunID || receipt.Generation != 1 || len(store.events) != 0 || store.version != 0 {
				t.Fatal("coalescing created work", receipt)
			}
		})
	}
}

func TestRetryReplayAndOwnershipBeforeReceipt(t *testing.T) {
	t.Parallel()
	store, service, command := newRetryFixture(t)
	finishRetryIntent(t, &store.intent, true, false)
	first, err := service.Retry(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	finishRetryIntent(t, &store.intent, true, false)
	command.CorrelationID = "another-trace"
	replay, err := service.Retry(t.Context(), command)
	if err != nil || replay != first || len(store.events) != 1 {
		t.Fatal("terminal replay changed operation", replay, err)
	}
	command.IdempotencyKey = "next"
	next, err := service.Retry(t.Context(), command)
	if err != nil || next.Generation != 3 || next.RunID == first.RunID {
		t.Fatal("new key did not start another eligible run", next, err)
	}
	command.IdempotencyKey = "retry"
	replay, err = service.Retry(t.Context(), command)
	if err != nil || replay != first {
		t.Fatal("older receipt lost", replay, err)
	}
	claims := store.claims
	command.OwnerID = uuid.New()
	if _, err := service.Retry(t.Context(), command); !errors.Is(err, itemusecase.ErrItemNotFound) || store.claims != claims {
		t.Fatal("foreign owner accessed receipt", err)
	}
	command.OwnerID = store.item.OwnerID()
	store.item = domain.Item{}
	if _, err := service.Retry(t.Context(), command); !errors.Is(err, itemusecase.ErrItemNotFound) || store.claims != claims {
		t.Fatal("deleted item replayed receipt", err)
	}
}

func TestRetryValidationConflictAndOverflow(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", strings.Repeat("x", 129), "tab\t", "unicode-я"} {
		store, service, command := newRetryFixture(t)
		command.IdempotencyKey = key
		if _, err := service.Retry(t.Context(), command); !errors.Is(err, ErrInvalidRequest) || store.claims != 0 {
			t.Fatal("invalid key reached persistence", err)
		}
	}
	store, service, command := newRetryFixture(t)
	store.receipts[command.IdempotencyKey] = domain.ProcessingRetryReceipt{
		ItemID:             uuid.New(),
		FingerprintVersion: 1,
	}
	if _, err := service.Retry(t.Context(), command); !errors.Is(err, ErrIdempotencyKeyReused) {
		t.Fatal("conflicting key accepted", err)
	}
	source, sourceErr := domain.NewTextSource("text with conflicting key")
	if sourceErr != nil {
		t.Fatal(sourceErr)
	}
	original := store.item
	store.item, sourceErr = domain.NewItem(command.ItemID, command.OwnerID, source, service.now())
	if sourceErr != nil {
		t.Fatal(sourceErr)
	}
	if _, retryErr := service.Retry(t.Context(), command); !errors.Is(retryErr, ErrIdempotencyKeyReused) {
		t.Fatal("conflicting key bypassed by source eligibility", retryErr)
	}
	store.item = original
	delete(store.receipts, command.IdempotencyKey)
	finishRetryIntent(t, &store.intent, true, false)
	state := store.intent.State()
	state.Generation = math.MaxInt64
	var err error
	store.intent, err = domain.RestoreProcessingIntent(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Retry(t.Context(), command); !errors.Is(err, domain.ErrProcessingCounterExhausted) ||
		len(store.events) != 0 {
		t.Fatal("overflow accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	claims := store.claims
	if _, err := service.Retry(ctx, command); !errors.Is(err, context.Canceled) || claims != store.claims {
		t.Fatal("cancelled request reached persistence", err)
	}
}
