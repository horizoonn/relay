package domain

import (
	"errors"
	"math"
	"testing"
	"time"
	"uuid"
)

func lifecycleRun(t *testing.T, phase Phase) Run {
	t.Helper()
	now := time.Now().UTC()
	r, err := NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	r.state.ExtractJobID = 1
	r.state.LastAttemptNumber = 1
	r.state.ActiveAttempt = Attempt{
		RunID:  r.state.ID,
		Number: 1,
		Token:  uuid.New(),
		Phase:  phase,
		Execution: Execution{
			JobID:       1,
			Attempt:     1,
			AttemptedAt: now,
		},
	}
	if phase == PhaseDeliver {
		r.state.State = RunResultPending
		r.state.DeliveryJobID = 2
		r.state.ActiveAttempt.Execution.JobID = 2
		r.state.ResultID = uuid.New()
		r.state.ResultHash = [32]byte{1}
		r.state.ResultOutcome = OutcomeReady
	}
	return r
}

func TestDispatchBudgetAndReplay(t *testing.T) {
	t.Parallel()
	r := lifecycleRun(t, PhaseExtract)
	for i := 1; i <= MaxFetchAttempts; i++ {
		started, err := r.StartOperation(r.state.ActiveAttempt)
		if err != nil || !started || r.state.FetchAttempts != i {
			t.Fatalf("dispatch %d: %v %v", i, started, err)
		}
		replay, replayErr := r.StartOperation(r.state.ActiveAttempt)
		if replayErr != nil || replay || r.state.FetchAttempts != i {
			t.Fatal("dispatch replay charged twice", replayErr)
		}
		r.state.OperationStarted = false
		r.state.ActiveAttempt.Number++
		r.state.LastAttemptNumber++
		r.state.ActiveAttempt.Execution.Attempt++
	}
	if _, err := r.StartOperation(r.state.ActiveAttempt); !errors.Is(err, ErrFetchBudgetExhausted) {
		t.Fatal("fetch budget exceeded", err)
	}
	if r.state.FetchAttempts != MaxFetchAttempts || r.state.OperationStarted {
		t.Fatal("rejected dispatch mutated run")
	}
	delivery := lifecycleRun(t, PhaseDeliver)
	delivery.state.DeliveryAttempts = 100
	started, err := delivery.StartOperation(delivery.state.ActiveAttempt)
	if err != nil || !started || delivery.state.DeliveryAttempts != 101 || delivery.state.FetchAttempts != 0 {
		t.Fatal("delivery spent fetch budget", err)
	}
	delivery.state.OperationStarted = false
	delivery.state.DeliveryAttempts = math.MaxInt64
	if _, err := delivery.StartOperation(delivery.state.ActiveAttempt); !errors.Is(err, ErrInvalidRun) {
		t.Fatal("delivery counter overflow", err)
	}
}

func TestTerminalTransitionsPreserveReceipt(t *testing.T) {
	t.Parallel()
	r := lifecycleRun(t, PhaseDeliver)
	original := r
	wrong := r.state.ActiveAttempt
	wrong.Token = uuid.New()
	if err := r.CompleteAcknowledged(
		wrong,
		r.state.ResultID,
		r.state.ResultHash,
		r.state.ResultOutcome,
		time.Now().UTC(),
	); !errors.Is(err, ErrInvalidAttempt) {
		t.Fatal("stale completion accepted", err)
	}
	if r != original {
		t.Fatal("rejected completion mutated run")
	}
	if err := r.CompleteAcknowledged(
		r.state.ActiveAttempt,
		r.state.ResultID,
		r.state.ResultHash,
		r.state.ResultOutcome,
		r.CreatedAt().Add(-time.Second),
	); err != nil || r.state.State != RunCompleted || !r.CompletedAt().Equal(r.CreatedAt()) {
		t.Fatal("completion failed", err)
	}
	if r.state.ResultID != original.state.ResultID ||
		r.state.ResultHash != original.state.ResultHash ||
		r.state.ResultOutcome != original.state.ResultOutcome {
		t.Fatal("receipt lost")
	}
	terminal := r
	if err := r.CompleteAcknowledged(
		r.state.ActiveAttempt,
		r.state.ResultID,
		r.state.ResultHash,
		r.state.ResultOutcome,
		time.Now().UTC(),
	); !errors.Is(err, ErrStaleAttempt) || r != terminal {
		t.Fatal("terminal completion accepted again", err)
	}
	if changed, err := r.Cancel(time.Now().UTC()); err != nil || changed || r != terminal {
		t.Fatal("completed state changed by cancellation", err)
	}
	pending := original
	if changed, err := pending.Cancel(pending.CreatedAt().Add(-time.Second)); err != nil ||
		!changed ||
		pending.state.State != RunCancelled ||
		pending.CompletedAt() != pending.CreatedAt() {
		t.Fatal("cancel failed", err)
	}
	if pending.state.ResultHash != original.state.ResultHash {
		t.Fatal("cancel lost receipt")
	}
	if err := pending.CompleteAcknowledged(
		pending.state.ActiveAttempt,
		pending.state.ResultID,
		pending.state.ResultHash,
		pending.state.ResultOutcome,
		time.Now().UTC(),
	); !errors.Is(err, ErrStaleAttempt) {
		t.Fatal("cancelled run completed", err)
	}
	if err := pending.ReconcileReceipt(
		pending.state.ResultID,
		pending.state.ResultHash,
		pending.state.ResultOutcome,
		time.Now().UTC(),
	); !errors.Is(err, ErrRunCancelled) {
		t.Fatal("cancelled run reconciled", err)
	}
}

func TestAcknowledgedAndReconciledReceipts(t *testing.T) {
	t.Parallel()
	run := lifecycleRun(t, PhaseExtract)
	now := run.CreatedAt()
	id, hash := uuid.New(), [32]byte{1}
	if err := run.CompleteAcknowledged(run.state.ActiveAttempt, id, hash, OutcomeReady, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if run.state.State != RunCompleted || run.state.ResultID != id || !run.CompletedAt().Equal(now) || run.Validate() != nil {
		t.Fatal("terminal receipt was not recovered", run)
	}

	reconciled, err := NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = reconciled.ReconcileReceipt(id, hash, OutcomeReady, now.Add(-time.Second)); err != nil ||
		reconciled.Validate() != nil ||
		!reconciled.CompletedAt().Equal(now) ||
		reconciled.state.State != RunCompleted ||
		reconciled.state.FetchAttempts != 0 {
		t.Fatal(reconciled, err)
	}
	completed := reconciled
	if err = reconciled.ReconcileReceipt(id, hash, OutcomeReady, now.Add(2*time.Second)); err != nil || reconciled != completed {
		t.Fatal("replay changed terminal receipt", err)
	}
	if err = reconciled.ReconcileReceipt(uuid.New(), hash, OutcomeReady, now.Add(2*time.Second)); !errors.Is(err, ErrResultConflict) ||
		reconciled != completed {
		t.Fatal("terminal conflict changed receipt", err)
	}
}

func TestExhaustedFetchRecoveryPreservesCountersAndRejectsIneligible(t *testing.T) {
	t.Parallel()
	run := lifecycleRun(t, PhaseExtract)
	run.state.FetchAttempts, run.state.OperationStarted = MaxFetchAttempts, true
	before := run
	id, hash := uuid.New(), [32]byte{1}
	changed, err := run.RecoverExhaustedFetch(run.state.ExtractJobID, id, hash, run.state.CreatedAt.Add(-time.Second))
	if err != nil || !changed {
		t.Fatal("recovery failed", err)
	}
	if run.state.State != RunResultPending ||
		run.state.ResultID != id ||
		run.state.ResultHash != hash ||
		run.state.ResultOutcome != OutcomeFailed ||
		run.state.ActiveAttempt != (Attempt{}) ||
		run.state.OperationStarted ||
		run.UpdatedAt() != before.UpdatedAt() ||
		run.state.LastAttemptNumber != before.state.LastAttemptNumber ||
		run.state.FetchAttempts != before.state.FetchAttempts ||
		run.state.DeliveryAttempts != 0 {
		t.Fatal("invalid recovery receipt")
	}
	if err := run.Validate(); err != nil {
		t.Fatal(err)
	}
	terminal := run
	if changed, err := run.RecoverExhaustedFetch(run.state.ExtractJobID, id, hash, run.state.CreatedAt); err != nil ||
		changed ||
		run != terminal {
		t.Fatal("recovery replay mutated receipt", err)
	}
	if _, err := run.RecoverExhaustedFetch(
		run.state.ExtractJobID,
		uuid.New(),
		hash,
		run.state.CreatedAt,
	); !errors.Is(err, ErrResultConflict) {
		t.Fatal("second recovery result accepted", err)
	}
	if err := RecoveryFailureResult().Validate(); err != nil {
		t.Fatal("invalid recovery result", err)
	}

	for _, reason := range []string{"budget", "reference", "cancelled", "ready"} {
		t.Run(reason, func(t *testing.T) {
			candidate := lifecycleRun(t, PhaseExtract)
			candidate.state.FetchAttempts = MaxFetchAttempts
			expected, want := candidate.state.ExtractJobID, ErrStaleAttempt
			switch reason {
			case "budget":
				candidate.state.FetchAttempts--
			case "reference":
				expected++
				want = ErrStaleExecution
			case "cancelled":
				candidate.state.State = RunCancelled
				candidate.state.CompletedAt = candidate.state.CreatedAt
				want = ErrRunCancelled
			case "ready":
				candidate.state.State = RunResultPending
				candidate.state.ResultID = uuid.New()
				candidate.state.ResultHash = [32]byte{2}
				candidate.state.ResultOutcome = OutcomeReady
				want = ErrResultConflict
			}
			snapshot := candidate
			if _, err := candidate.RecoverExhaustedFetch(expected, uuid.New(), [32]byte{1}, candidate.state.CreatedAt); !errors.Is(err, want) {
				t.Fatal("invalid recovery accepted", err)
			}
			if candidate != snapshot {
				t.Fatal("rejected recovery mutated state")
			}
		})
	}
}

func TestJobReplacementPreservesHistoryAndRejectsInvalidTransitions(t *testing.T) {
	t.Parallel()
	for _, phase := range []Phase{PhaseExtract, PhaseDeliver} {
		t.Run(string(phase), func(t *testing.T) {
			run := lifecycleRun(t, phase)
			run.state.FetchAttempts, run.state.DeliveryAttempts = 2, 7
			run.state.OperationStarted = true
			before := run
			oldID := run.state.ActiveAttempt.Execution.JobID
			if err := run.ReplaceJob(phase, oldID, 3, run.state.CreatedAt.Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			if run.state.ActiveAttempt != (Attempt{}) ||
				run.state.OperationStarted ||
				run.state.LastAttemptNumber != before.state.LastAttemptNumber ||
				run.state.FetchAttempts != before.state.FetchAttempts ||
				run.state.DeliveryAttempts != before.state.DeliveryAttempts ||
				run.state.ResultID != before.state.ResultID ||
				run.state.ResultHash != before.state.ResultHash ||
				run.state.State != before.state.State ||
				run.UpdatedAt() != before.UpdatedAt() {
				t.Fatal("replacement lost history or retained fence")
			}
			if err := run.Validate(); err != nil {
				t.Fatal(err)
			}
			if _, err := run.StartOperation(before.state.ActiveAttempt); !errors.Is(err, ErrStaleAttempt) {
				t.Fatal("old token dispatched", err)
			}
			if err := run.CheckJobReplacement(phase, oldID); !errors.Is(err, ErrStaleExecution) {
				t.Fatal("old reference accepted", err)
			}
		})
	}
	cases := []struct {
		name              string
		phase             Phase
		change            func(*Run)
		expectedID, newID int64
		want              error
	}{
		{
			name:       "fetch exhausted",
			phase:      PhaseExtract,
			change:     func(r *Run) { r.state.FetchAttempts = MaxFetchAttempts },
			expectedID: 1,
			newID:      3,
			want:       ErrFetchBudgetExhausted,
		},
		{
			name:       "number exhausted",
			phase:      PhaseExtract,
			change:     func(r *Run) { r.state.LastAttemptNumber = math.MaxInt64; r.state.ActiveAttempt.Number = math.MaxInt64 },
			expectedID: 1,
			newID:      3,
			want:       ErrInvalidAttempt,
		},
		{
			name:       "delivery overflow",
			phase:      PhaseDeliver,
			change:     func(r *Run) { r.state.DeliveryAttempts = math.MaxInt64 },
			expectedID: 2,
			newID:      3,
			want:       ErrInvalidRun,
		},
		{
			name:       "stale reference",
			phase:      PhaseExtract,
			change:     func(*Run) {},
			expectedID: 7,
			newID:      3,
			want:       ErrStaleExecution,
		},
		{
			name:       "same reference",
			phase:      PhaseExtract,
			change:     func(*Run) {},
			expectedID: 1,
			newID:      1,
			want:       ErrInvalidAttempt,
		},
		{
			name:       "completed",
			phase:      PhaseDeliver,
			change:     func(r *Run) { r.state.State = RunCompleted; r.state.CompletedAt = r.state.CreatedAt },
			expectedID: 2,
			newID:      3,
			want:       ErrStaleAttempt,
		},
		{
			name:       "cancelled",
			phase:      PhaseExtract,
			change:     func(r *Run) { r.state.State = RunCancelled; r.state.CompletedAt = r.state.CreatedAt },
			expectedID: 1,
			newID:      3,
			want:       ErrRunCancelled,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := lifecycleRun(t, tc.phase)
			tc.change(&run)
			before := run
			if err := run.ReplaceJob(tc.phase, tc.expectedID, tc.newID, run.state.CreatedAt); !errors.Is(err, tc.want) {
				t.Fatalf("ReplaceJob() error = %v, want %v", err, tc.want)
			}
			if run != before {
				t.Fatal("rejected replacement changed state")
			}
		})
	}
}
