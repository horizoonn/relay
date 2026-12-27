package domain_test

import (
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestRunExecutionReplayAndTakeover(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, bindErr := run.BindJob(domain.PhaseExtract, 1, now); bindErr != nil {
		t.Fatal(bindErr)
	}
	execution := domain.Execution{
		JobID:       1,
		Attempt:     1,
		AttemptedAt: now,
	}
	attempt, changed, err := run.ReserveAttempt(domain.PhaseExtract, execution, 0, uuid.New(), now)
	if err != nil || !changed || attempt.Number != 1 {
		t.Fatal(attempt, changed, err)
	}
	if started, startErr := run.StartOperation(attempt); startErr != nil || !started {
		t.Fatal(started, startErr)
	}
	before := run.Snapshot()
	replayed, changed, err := run.ReserveAttempt(domain.PhaseExtract, execution, 0, uuid.New(), now.Add(time.Second))
	if err != nil || changed || replayed != attempt || run.Snapshot() != before {
		t.Fatal("reservation replay mutated run", err)
	}
	attempt, _, err = run.ReserveAttempt(domain.PhaseExtract, execution, 10, uuid.New(), now)
	if err != nil || attempt.Number != 11 || !run.OperationStarted() || run.FetchAttempts() != 1 {
		t.Fatal("floor recovery reset dispatch", err)
	}
	execution.Attempt++
	execution.AttemptedAt = now.Add(time.Second)
	attempt, _, err = run.ReserveAttempt(domain.PhaseExtract, execution, 0, uuid.New(), now.Add(time.Second))
	if err != nil || attempt.Number != 12 || run.OperationStarted() {
		t.Fatal("takeover retained old dispatch", err)
	}
	if started, err := run.StartOperation(attempt); err != nil || !started || run.FetchAttempts() != 2 {
		t.Fatal(started, err)
	}
	id, hash := uuid.New(), [32]byte{1}
	if changed, err := run.AcceptResult(attempt, id, hash, domain.OutcomeReady, now.Add(-time.Second)); err != nil ||
		!changed || !run.UpdatedAt().Equal(execution.AttemptedAt) {
		t.Fatal(changed, err)
	}
	before = run.Snapshot()
	if changed, err := run.AcceptResult(
		attempt,
		id,
		hash,
		domain.OutcomeReady,
		now.Add(-time.Second),
	); err != nil ||
		changed ||
		run.Snapshot() != before {
		t.Fatal("receipt replay changed immutable result", err)
	}
	if _, err := run.AcceptResult(attempt, uuid.New(), hash, domain.OutcomeReady, now); !errors.Is(err, domain.ErrResultConflict) ||
		run.Snapshot() != before {
		t.Fatal("conflict changed run", err)
	}
}

func TestRunRestorationProtectsStateAndRequiresCompletedReceipt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := run.Snapshot()
	snapshot.State, snapshot.CompletedAt = domain.RunCompleted, now
	if _, restoreErr := domain.RestoreRun(snapshot); !errors.Is(restoreErr, domain.ErrInvalidRun) {
		t.Fatal("completed without receipt restored", restoreErr)
	}
	snapshot.ResultID, snapshot.ResultOutcome = uuid.New(), domain.OutcomeFailed
	restored, err := domain.RestoreRun(snapshot)
	if err != nil {
		t.Fatal("receipt without payload/job history must restore", err)
	}
	snapshot.ID = uuid.Nil()
	if restored.ID() == uuid.Nil() || run.State() != domain.RunPending {
		t.Fatal("mutable snapshot escaped into run")
	}
}

func TestRunDeliveryBindingAndExecution(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if creationErr := run.ValidateForCreation(); creationErr != nil {
		t.Fatal(creationErr)
	}
	snapshot := run.Snapshot()
	snapshot.State, snapshot.ResultID, snapshot.ResultOutcome = domain.RunResultPending, uuid.New(), domain.OutcomeFailed
	run, err = domain.RestoreRun(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if creationErr := run.ValidateForCreation(); !errors.Is(creationErr, domain.ErrInvalidRun) {
		t.Fatal("execution history accepted at initial handoff", creationErr)
	}
	before := run.Snapshot()
	if _, bindErr := run.BindRecoveredDelivery(uuid.New(), snapshot.ResultHash, 2, now); !errors.Is(bindErr, domain.ErrResultConflict) ||
		run.Snapshot() != before {
		t.Fatal("wrong recovery receipt changed run", bindErr)
	}
	if changed, bindErr := run.BindRecoveredDelivery(snapshot.ResultID, snapshot.ResultHash, 2, now); bindErr != nil || !changed {
		t.Fatal("recovery delivery not bound", bindErr)
	}
	before = run.Snapshot()
	if changed, bindErr := run.BindJob(domain.PhaseDeliver, 2, now.Add(time.Second)); bindErr != nil ||
		changed ||
		run.Snapshot() != before {
		t.Fatal("binding replay changed run", bindErr)
	}
	if _, bindErr := run.BindJob(domain.PhaseDeliver, 3, now); !errors.Is(bindErr, domain.ErrStaleAttempt) ||
		run.Snapshot() != before {
		t.Fatal("binding replaced existing job", bindErr)
	}
	execution := domain.Execution{
		JobID:       2,
		Attempt:     1,
		AttemptedAt: now,
	}
	if executionErr := run.CheckExecution(domain.PhaseDeliver, execution); executionErr != nil {
		t.Fatal("bound execution rejected", executionErr)
	}
	execution.JobID++
	if executionErr := run.CheckExecution(domain.PhaseDeliver, execution); !errors.Is(executionErr, domain.ErrStaleExecution) {
		t.Fatal("unbound execution accepted", executionErr)
	}
}
