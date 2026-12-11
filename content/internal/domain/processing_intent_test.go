package domain_test

import (
	"crypto/sha256"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
)

var (
	processingItemID   = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	processingRunID    = uuid.MustParse("00000000-0000-0000-0000-000000000002")
	processingOtherID  = uuid.MustParse("00000000-0000-0000-0000-000000000003")
	processingToken    = uuid.MustParse("00000000-0000-0000-0000-000000000004")
	processingResultID = uuid.MustParse("00000000-0000-0000-0000-000000000005")
	processingTime     = time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC)
)

func newProcessingIntent(t *testing.T) domain.ProcessingIntent {
	t.Helper()
	intent, err := domain.NewProcessingIntent(processingItemID, processingRunID, processingTime)
	if err != nil {
		t.Fatal(err)
	}
	return intent
}

func intentAttempt(
	intent domain.ProcessingIntent,
	number int64,
	phase domain.ProcessingPhase,
) domain.ProcessingAttempt {
	state := intent.State()
	return domain.ProcessingAttempt{
		ItemID:     state.ItemID,
		RunID:      state.RunID,
		Generation: state.Generation,
		Number:     number,
		Token:      processingToken,
		Phase:      phase,
	}
}

func beginIntent(t *testing.T, intent *domain.ProcessingIntent, attempt domain.ProcessingAttempt) {
	t.Helper()
	decision, err := intent.Begin(attempt, processingTime.Add(time.Minute))
	if err != nil || decision != domain.ProcessingBeginStarted {
		t.Fatalf("Begin() = %q, %v", decision, err)
	}
	if err := intent.Validate(); err != nil {
		t.Fatal(err)
	}
}

func intentCompletion(
	attempt domain.ProcessingAttempt,
	result domain.ProcessingResult,
) domain.ProcessingCompletion {
	return domain.ProcessingCompletion{
		Attempt:    attempt,
		ResultID:   processingResultID,
		ResultHash: sha256.Sum256([]byte("opaque wire digest fixture")),
		Result:     result,
	}
}

func completeIntent(
	t *testing.T,
	intent *domain.ProcessingIntent,
	result domain.ProcessingResult,
	previous *domain.EnrichmentSnapshot,
) domain.ProcessingCompletion {
	t.Helper()
	attempt := intentAttempt(*intent, 2, domain.ProcessingDeliver)
	beginIntent(t, intent, attempt)
	completion := intentCompletion(attempt, result)
	decision, err := intent.ApplyResult(completion, previous, processingTime.Add(2*time.Minute))
	if err != nil || decision != domain.ProcessingApplied {
		t.Fatalf("ApplyResult() = %q, %v", decision, err)
	}
	if err := intent.Validate(); err != nil {
		t.Fatal(err)
	}
	return completion
}

func TestProcessingIntentBeginFencesOldAttempts(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	if state := intent.State(); state.Generation != 1 || state.Status != domain.ProcessingPending || state.AttemptNo != 0 {
		t.Fatal("new intent is not pending generation 1")
	}
	first := intentAttempt(intent, 1, domain.ProcessingExtract)
	beginIntent(t, &intent, first)
	before := intent.State()
	decision, err := intent.Begin(first, processingTime.Add(time.Hour))
	if err != nil || decision != domain.ProcessingBeginStarted || !reflect.DeepEqual(before, intent.State()) {
		t.Fatalf("duplicate Begin changed state: %q, %v", decision, err)
	}
	for _, tt := range []struct {
		name   string
		change func(*domain.ProcessingAttempt)
		want   error
	}{
		{
			name:   "same number different token",
			change: func(a *domain.ProcessingAttempt) { a.Token = processingOtherID },
			want:   domain.ErrStaleProcessingAttempt,
		},
		{
			name:   "same number different phase",
			change: func(a *domain.ProcessingAttempt) { a.Phase = domain.ProcessingDeliver },
			want:   domain.ErrStaleProcessingAttempt,
		},
		{
			name:   "different item",
			change: func(a *domain.ProcessingAttempt) { a.ItemID = processingOtherID },
			want:   domain.ErrStaleProcessingRun,
		},
		{
			name:   "different run",
			change: func(a *domain.ProcessingAttempt) { a.RunID = processingOtherID },
			want:   domain.ErrStaleProcessingRun,
		},
		{
			name:   "different generation",
			change: func(a *domain.ProcessingAttempt) { a.Generation++ },
			want:   domain.ErrStaleProcessingRun,
		},
		{
			name:   "missing token",
			change: func(a *domain.ProcessingAttempt) { a.Token = uuid.Nil() },
			want:   domain.ErrInvalidProcessingState,
		},
		{
			name:   "zero attempt",
			change: func(a *domain.ProcessingAttempt) { a.Number = 0 },
			want:   domain.ErrInvalidProcessingState,
		},
		{
			name:   "negative attempt",
			change: func(a *domain.ProcessingAttempt) { a.Number = -1 },
			want:   domain.ErrInvalidProcessingState,
		},
		{
			name:   "invalid phase",
			change: func(a *domain.ProcessingAttempt) { a.Phase = "render" },
			want:   domain.ErrInvalidProcessingState,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attempt := first
			tt.change(&attempt)
			_, err := intent.Begin(attempt, processingTime)
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(before, intent.State()) {
				t.Fatalf("Begin() error = %v; want %v with unchanged state", err, tt.want)
			}
		})
	}
	next := intentAttempt(intent, 3, domain.ProcessingDeliver)
	next.Token = processingOtherID
	beginIntent(t, &intent, next)
	if state := intent.State(); state.AttemptNo != 3 ||
		state.AttemptPhase != domain.ProcessingDeliver ||
		!state.StartedAt.Equal(before.StartedAt) {
		t.Fatal("takeover did not preserve first start time or register new attempt")
	}
	before = intent.State()
	if _, err := intent.Begin(first, processingTime); !errors.Is(err, domain.ErrStaleProcessingAttempt) ||
		!reflect.DeepEqual(before, intent.State()) {
		t.Fatal("old attempt was not fenced")
	}
}

func TestProcessingIntentTakeoverFencesLateResult(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	oldAttempt := intentAttempt(intent, 1, domain.ProcessingDeliver)
	beginIntent(t, &intent, oldAttempt)
	oldResult := intentCompletion(oldAttempt, readyProcessingResult())
	newAttempt := intentAttempt(intent, 2, domain.ProcessingDeliver)
	newAttempt.Token = processingOtherID
	beginIntent(t, &intent, newAttempt)
	before := intent.State()
	_, err := intent.ApplyResult(oldResult, nil, processingTime)
	if !errors.Is(err, domain.ErrStaleProcessingAttempt) || !reflect.DeepEqual(before, intent.State()) {
		t.Fatal("late result from superseded attempt changed state", err)
	}
	decision, applyErr := intent.ApplyResult(intentCompletion(newAttempt, readyProcessingResult()), nil, processingTime)
	if applyErr != nil || decision != domain.ProcessingApplied {
		t.Fatalf("current attempt ApplyResult() = %q, %v", decision, applyErr)
	}
}

func TestProcessingIntentFailedReceiptIsIdempotent(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	completion := completeIntent(t, &intent, failedProcessingResult(), nil)
	before := intent.State()
	decision, err := intent.ApplyResult(completion, nil, processingTime.Add(time.Hour))
	if err != nil || decision != domain.ProcessingAlreadyApplied || !reflect.DeepEqual(before, intent.State()) {
		t.Fatalf("failed result replay = %q, %v", decision, err)
	}
}

func TestProcessingIntentTerminalReceipt(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	completion := completeIntent(t, &intent, readyProcessingResult(), nil)
	before := intent.State()
	if before.Status != domain.ProcessingReady || before.SnapshotDecision != domain.SnapshotAccepted {
		t.Fatal("ready result not recorded")
	}
	replay := completion
	replay.Attempt.Number = 1
	replay.Attempt.Token = processingOtherID
	decision, err := intent.ApplyResult(replay, nil, processingTime.Add(time.Hour))
	if err != nil || decision != domain.ProcessingAlreadyApplied || !reflect.DeepEqual(before, intent.State()) {
		t.Fatalf("receipt replay = %q, %v", decision, err)
	}
	for _, tt := range []struct {
		name   string
		change func(*domain.ProcessingCompletion)
		want   error
	}{
		{
			name:   "conflicting result ID",
			change: func(c *domain.ProcessingCompletion) { c.ResultID = processingOtherID },
			want:   domain.ErrProcessingResultConflict,
		},
		{
			name:   "conflicting hash",
			change: func(c *domain.ProcessingCompletion) { c.ResultHash[0] ^= 1 },
			want:   domain.ErrProcessingResultConflict,
		},
		{
			name:   "different generation",
			change: func(c *domain.ProcessingCompletion) { c.Attempt.Generation++ },
			want:   domain.ErrStaleProcessingRun,
		},
		{
			name:   "different run",
			change: func(c *domain.ProcessingCompletion) { c.Attempt.RunID = processingOtherID },
			want:   domain.ErrStaleProcessingRun,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := completion
			tt.change(&c)
			_, applyErr := intent.ApplyResult(c, nil, processingTime)
			if !errors.Is(applyErr, tt.want) || !reflect.DeepEqual(before, intent.State()) {
				t.Fatalf("ApplyResult() error = %v; want %v with unchanged receipt", applyErr, tt.want)
			}
		})
	}
	decisionBegin, err := intent.Begin(intentAttempt(intent, 100, domain.ProcessingExtract), processingTime)
	if err != nil || decisionBegin != domain.ProcessingBeginCompleted || !reflect.DeepEqual(before, intent.State()) {
		t.Fatal("terminal Begin did not preserve receipt")
	}
}

func TestProcessingIntentApplyRequiresRegisteredDelivery(t *testing.T) {
	t.Parallel()
	for _, phase := range []domain.ProcessingPhase{"", domain.ProcessingExtract, domain.ProcessingDeliver} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			intent := newProcessingIntent(t)
			if phase != "" {
				beginIntent(t, &intent, intentAttempt(intent, 1, phase))
			}
			before := intent.State()
			attempt := intentAttempt(intent, 1, domain.ProcessingDeliver)
			if phase == domain.ProcessingDeliver {
				attempt.Token = processingOtherID
			}
			_, err := intent.ApplyResult(intentCompletion(attempt, readyProcessingResult()), nil, processingTime)
			if !errors.Is(err, domain.ErrStaleProcessingAttempt) || !reflect.DeepEqual(before, intent.State()) {
				t.Fatal("unregistered delivery changed state", err)
			}
		})
	}
}

func TestProcessingIntentRetryLifecycleKeepsSnapshot(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	result := readyProcessingResult()
	result.Limitations = []domain.ProcessingLimitation{domain.LimitationParserError}
	oldCompletion := completeIntent(t, &intent, result, nil)
	snapshot, err := domain.NewEnrichmentSnapshot(
		processingItemID,
		processingRunID,
		1,
		processingResultID,
		result,
		processingTime,
	)
	if err != nil {
		t.Fatal(err)
	}
	beforeSnapshot := snapshot
	decision, err := intent.Retry(processingOtherID, processingTime.Add(time.Hour))
	if err != nil || decision != domain.ProcessingRetryStart {
		t.Fatal("limited ready must allow retry", err)
	}
	state := intent.State()
	if state.Generation != 2 || state.RunID != processingOtherID || state.Status != domain.ProcessingPending ||
		state.ResultID != uuid.Nil() ||
		state.Outcome != "" ||
		state.AttemptNo != 0 ||
		len(state.Limitations) != 0 ||
		!state.CompletedAt.IsZero() {
		t.Fatal("retry did not reset the intent")
	}
	if validateErr := intent.Validate(); validateErr != nil {
		t.Fatal(validateErr)
	}
	_, err = intent.ApplyResult(oldCompletion, &snapshot, processingTime)
	if !errors.Is(err, domain.ErrStaleProcessingRun) || !reflect.DeepEqual(state, intent.State()) {
		t.Fatal("old run was not fenced", err)
	}
	completeIntent(t, &intent, failedProcessingResult(), &snapshot)
	state = intent.State()
	if state.Status != domain.ProcessingFailed || state.SnapshotDecision != domain.SnapshotRetained ||
		state.ErrorCode != domain.ProcessingErrorFetchTimeout || !reflect.DeepEqual(snapshot, beforeSnapshot) {
		t.Fatal("failed retry lost previous snapshot or its current outcome")
	}
	decision, err = intent.Retry(uuid.MustParse("00000000-0000-0000-0000-000000000006"), processingTime.Add(2*time.Hour))
	if err != nil || decision != domain.ProcessingRetryStart || intent.State().Generation != 3 {
		t.Fatal("failed retry cannot start another generation", err)
	}
}

func TestProcessingIntentRetryCoalescesOrRejectsWithoutChanges(t *testing.T) {
	t.Parallel()
	for _, status := range []domain.ProcessingState{
		domain.ProcessingPending,
		domain.ProcessingInProgress,
		domain.ProcessingReady,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			intent := newProcessingIntent(t)
			if status == domain.ProcessingInProgress {
				beginIntent(t, &intent, intentAttempt(intent, 1, domain.ProcessingExtract))
			}
			if status == domain.ProcessingReady {
				completeIntent(t, &intent, readyProcessingResult(), nil)
			}
			before := intent.State()
			want := domain.ProcessingRetryCoalesce
			if status == domain.ProcessingReady {
				want = domain.ProcessingRetryReject
			}
			got, err := intent.Retry(uuid.Nil(), time.Time{})
			if err != nil || got != want || !reflect.DeepEqual(before, intent.State()) {
				t.Fatalf("Retry() = %q, %v; want %q unchanged", got, err, want)
			}
		})
	}
}

func TestProcessingIntentApplySnapshotDecisions(t *testing.T) {
	t.Parallel()
	metadata := readyProcessingResult()
	metadata.PlainText, metadata.Coverage.BodyAvailable = "", false
	truncated := readyProcessingResult()
	truncated.Coverage.TextTruncated = true
	truncated.Limitations = []domain.ProcessingLimitation{domain.LimitationTextTruncated}
	for _, tt := range []struct {
		name     string
		result   domain.ProcessingResult
		previous bool
		want     domain.SnapshotDecision
	}{
		{
			name:     "first failure",
			result:   failedProcessingResult(),
			previous: false,
			want:     domain.SnapshotNone,
		},
		{
			name:     "failure with snapshot",
			result:   failedProcessingResult(),
			previous: true,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "ready replaces snapshot",
			result:   readyProcessingResult(),
			previous: true,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "metadata cannot replace body",
			result:   metadata,
			previous: true,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "truncated body cannot replace full body",
			result:   truncated,
			previous: true,
			want:     domain.SnapshotRetained,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			intent := newProcessingIntent(t)
			var previous *domain.EnrichmentSnapshot
			if tt.previous {
				s, err := domain.NewEnrichmentSnapshot(
					processingItemID,
					processingOtherID,
					1,
					processingOtherID,
					readyProcessingResult(),
					processingTime,
				)
				if err != nil {
					t.Fatal(err)
				}
				previous = &s
			}
			completeIntent(t, &intent, tt.result, previous)
			if intent.State().SnapshotDecision != tt.want {
				t.Fatalf("snapshot decision = %q; want %q", intent.State().SnapshotDecision, tt.want)
			}
		})
	}
}

func TestProcessingIntentRejectsInvalidMutations(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	attempt := intentAttempt(intent, 1, domain.ProcessingDeliver)
	if _, err := intent.Begin(attempt, time.Time{}); !errors.Is(err, domain.ErrInvalidProcessingState) {
		t.Fatal(err)
	}
	beginIntent(t, &intent, attempt)
	before := intent.State()
	completion := intentCompletion(attempt, readyProcessingResult())
	for _, tt := range []struct {
		name   string
		change func(*domain.ProcessingCompletion)
		want   error
	}{
		{
			name:   "missing result ID",
			change: func(c *domain.ProcessingCompletion) { c.ResultID = uuid.Nil() },
			want:   domain.ErrInvalidProcessingResult,
		},
		{
			name:   "bad payload",
			change: func(c *domain.ProcessingCompletion) { c.Result.Coverage.BodyAvailable = false },
			want:   domain.ErrInvalidProcessingResult,
		},
		{
			name:   "stale number",
			change: func(c *domain.ProcessingCompletion) { c.Attempt.Number++ },
			want:   domain.ErrStaleProcessingAttempt,
		},
		{
			name:   "wrong phase",
			change: func(c *domain.ProcessingCompletion) { c.Attempt.Phase = domain.ProcessingExtract },
			want:   domain.ErrStaleProcessingAttempt,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := completion
			tt.change(&c)
			_, err := intent.ApplyResult(c, nil, processingTime)
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(before, intent.State()) {
				t.Fatal("invalid completion changed state", err)
			}
		})
	}
	if _, err := intent.ApplyResult(completion, nil, time.Time{}); !errors.Is(err, domain.ErrInvalidProcessingResult) ||
		!reflect.DeepEqual(before, intent.State()) {
		t.Fatal("missing timestamp changed state", err)
	}
	for _, invalidOrigin := range []string{"item", "generation"} {
		s, err := domain.NewEnrichmentSnapshot(
			processingItemID,
			processingOtherID,
			1,
			processingOtherID,
			readyProcessingResult(),
			processingTime,
		)
		if err != nil {
			t.Fatal(err)
		}
		if invalidOrigin == "item" {
			s.ItemID = processingOtherID
		} else {
			s.Generation++
		}
		if _, err := intent.ApplyResult(completion, &s, processingTime); !errors.Is(err, domain.ErrInvalidSnapshot) ||
			!reflect.DeepEqual(before, intent.State()) {
			t.Fatal("invalid snapshot origin changed state", err)
		}
	}
}

func TestProcessingIntentStateOwnsLimitations(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	result := readyProcessingResult()
	result.Limitations = []domain.ProcessingLimitation{domain.LimitationParserError}
	completeIntent(t, &intent, result, nil)
	result.Limitations[0] = domain.LimitationBodyRejected
	if intent.State().Limitations[0] != domain.LimitationParserError {
		t.Fatal("intent shares completion limitations")
	}
	state := intent.State()
	restored, err := domain.RestoreProcessingIntent(state)
	if err != nil {
		t.Fatal(err)
	}
	state.Limitations[0] = domain.LimitationBodyRejected
	if restored.State().Limitations[0] != domain.LimitationParserError ||
		intent.State().Limitations[0] != domain.LimitationParserError {
		t.Fatal("state export or restore shares limitations")
	}
}

func TestProcessingIntentRejectsInvalidRetryAndOverflow(t *testing.T) {
	t.Parallel()
	intent := newProcessingIntent(t)
	completeIntent(t, &intent, failedProcessingResult(), nil)
	before := intent.State()
	for _, tt := range []struct {
		name string
		id   uuid.UUID
		now  time.Time
	}{
		{
			name: "missing run",
			id:   uuid.Nil(),
			now:  processingTime,
		}, {
			name: "reused run",
			id:   processingRunID,
			now:  processingTime,
		}, {
			name: "missing time",
			id:   processingOtherID,
			now:  time.Time{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := intent.Retry(tt.id, tt.now)
			if !errors.Is(err, domain.ErrInvalidProcessingState) || !reflect.DeepEqual(before, intent.State()) {
				t.Fatal("invalid retry changed state", err)
			}
		})
	}
	before.Generation = math.MaxInt64
	maxIntent, err := domain.RestoreProcessingIntent(before)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maxIntent.Retry(processingOtherID, processingTime); !errors.Is(err, domain.ErrProcessingCounterExhausted) ||
		!reflect.DeepEqual(before, maxIntent.State()) {
		t.Fatal("generation overflow changed state", err)
	}
}

func TestRestoreProcessingIntentRejectsInvalidState(t *testing.T) {
	t.Parallel()
	pending := newProcessingIntent(t)
	processing := newProcessingIntent(t)
	beginIntent(t, &processing, intentAttempt(processing, 1, domain.ProcessingExtract))
	ready := newProcessingIntent(t)
	completeIntent(t, &ready, readyProcessingResult(), nil)
	failed := newProcessingIntent(t)
	completeIntent(t, &failed, failedProcessingResult(), nil)
	for _, tt := range []struct {
		name   string
		base   domain.ProcessingIntentState
		change func(*domain.ProcessingIntentState)
	}{
		{
			name:   "missing item",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.ItemID = uuid.Nil() },
		},
		{
			name:   "missing run",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.RunID = uuid.Nil() },
		},
		{
			name:   "zero generation",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.Generation = 0 },
		},
		{
			name:   "missing request time",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.RequestedAt = time.Time{} },
		},
		{
			name:   "unknown status",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.Status = "partial" },
		},
		{
			name:   "pending with attempt",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.AttemptNo = 1 },
		},
		{
			name:   "pending with outcome",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.Outcome = domain.ProcessingOutcomeReady },
		},
		{
			name:   "pending with hash",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.ResultHash[0] = 1 },
		},
		{
			name:   "pending with start",
			base:   pending.State(),
			change: func(s *domain.ProcessingIntentState) { s.StartedAt = processingTime },
		},
		{
			name:   "processing without start",
			base:   processing.State(),
			change: func(s *domain.ProcessingIntentState) { s.StartedAt = time.Time{} },
		},
		{
			name:   "processing without token",
			base:   processing.State(),
			change: func(s *domain.ProcessingIntentState) { s.AttemptToken = uuid.Nil() },
		},
		{
			name:   "processing with result",
			base:   processing.State(),
			change: func(s *domain.ProcessingIntentState) { s.ResultID = processingResultID },
		},
		{
			name:   "ready with extraction phase",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.AttemptPhase = domain.ProcessingExtract },
		},
		{
			name:   "ready without outcome",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.Outcome = "" },
		},
		{
			name:   "ready without result ID",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.ResultID = uuid.Nil() },
		},
		{
			name:   "ready without completion",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.CompletedAt = time.Time{} },
		},
		{
			name:   "ready with error",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.ErrorCode = domain.ProcessingErrorFetchTimeout },
		},
		{
			name:   "ready with absent snapshot",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.SnapshotDecision = domain.SnapshotNone },
		},
		{
			name: "duplicate limitation",
			base: ready.State(),
			change: func(s *domain.ProcessingIntentState) {
				s.Limitations = []domain.ProcessingLimitation{
					domain.LimitationParserError,
					domain.LimitationParserError,
				}
			},
		},
		{
			name:   "unknown limitation",
			base:   ready.State(),
			change: func(s *domain.ProcessingIntentState) { s.Limitations = []domain.ProcessingLimitation{"unknown"} },
		},
		{
			name:   "failed without error",
			base:   failed.State(),
			change: func(s *domain.ProcessingIntentState) { s.ErrorCode = "" },
		},
		{
			name:   "failed with accepted snapshot",
			base:   failed.State(),
			change: func(s *domain.ProcessingIntentState) { s.SnapshotDecision = domain.SnapshotAccepted },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			state := tt.base
			tt.change(&state)
			_, err := domain.RestoreProcessingIntent(state)
			if !errors.Is(err, domain.ErrInvalidProcessingState) {
				t.Fatalf("RestoreProcessingIntent() error = %v; want ErrInvalidProcessingState", err)
			}
		})
	}
}

func TestProcessingDeletionGeneration(t *testing.T) {
	now := time.Now().UTC()
	intent, err := domain.NewProcessingIntent(uuid.New(), uuid.New(), now)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := intent.DeletionGeneration()
	if err != nil || generation != 2 || intent.State().Generation != 1 {
		t.Fatal("deletion boundary changed intent", generation, err)
	}
	state := intent.State()
	state.Generation = math.MaxInt64
	intent, err = domain.RestoreProcessingIntent(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intent.DeletionGeneration(); !errors.Is(err, domain.ErrProcessingCounterExhausted) {
		t.Fatal("generation wrapped on deletion", err)
	}
}
