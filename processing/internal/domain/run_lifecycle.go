package domain

import (
	"math"
	"time"
	"uuid"
)

func RecoveryFailureResult() Result {
	return Result{
		Outcome:          OutcomeFailed,
		ErrorCode:        ErrorInternalError,
		ExtractorVersion: "relay-recovery-v1",
	}
}

func (r *Run) Complete(
	attempt Attempt,
	resultID uuid.UUID,
	hash [32]byte,
	now time.Time,
) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if err := attempt.Validate(); err != nil {
		return false, err
	}
	if attempt.RunID != r.state.ID ||
		attempt.Phase != PhaseDeliver ||
		resultID == uuid.Nil() ||
		!validRunTime(now) {
		return false, ErrInvalidAttempt
	}
	if r.state.State == RunCancelled {
		return false, ErrRunCancelled
	}
	if r.state.ResultID != resultID || r.state.ResultHash != hash {
		return false, ErrResultConflict
	}
	if r.state.State == RunCompleted {
		return false, nil
	}
	if r.state.State != RunResultPending || !r.state.ActiveAttempt.Equal(attempt) {
		return false, ErrStaleAttempt
	}
	r.state.State = RunCompleted
	r.state.CompletedAt = maxRunTime(r.state.CreatedAt, now)
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return true, nil
}

func (r *Run) CompleteAcknowledged(
	a Attempt,
	id uuid.UUID,
	hash [32]byte,
	outcome Outcome,
	now time.Time,
) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if a.Validate() != nil ||
		!r.state.ActiveAttempt.Equal(a) ||
		id == uuid.Nil() ||
		(outcome != OutcomeReady && outcome != OutcomeFailed) ||
		!validRunTime(now) {
		return ErrInvalidAttempt
	}
	if r.state.State != RunPending && r.state.State != RunResultPending {
		return ErrStaleAttempt
	}
	if r.state.ResultID != uuid.Nil() &&
		(r.state.ResultID != id || r.state.ResultHash != hash || r.state.ResultOutcome != outcome) {
		return ErrResultConflict
	}
	r.state.ResultID = id
	r.state.ResultHash = hash
	r.state.ResultOutcome = outcome
	r.state.State = RunCompleted
	r.state.CompletedAt = maxRunTime(r.state.CreatedAt, now)
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return nil
}

func (r *Run) ReconcileReceipt(id uuid.UUID, hash [32]byte, outcome Outcome, now time.Time) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if id == uuid.Nil() ||
		(outcome != OutcomeReady && outcome != OutcomeFailed) ||
		!validRunTime(now) {
		return ErrInvalidResult
	}
	if r.state.State == RunCancelled {
		return ErrRunCancelled
	}
	if r.state.ResultID != uuid.Nil() &&
		(r.state.ResultID != id || r.state.ResultHash != hash || r.state.ResultOutcome != outcome) {
		return ErrResultConflict
	}
	if r.state.State == RunCompleted {
		return nil
	}
	r.state.ResultID, r.state.ResultHash, r.state.ResultOutcome = id, hash, outcome
	r.state.State = RunCompleted
	r.state.CompletedAt = maxRunTime(r.state.CreatedAt, now)
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return nil
}

func (r *Run) Cancel(now time.Time) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if !validRunTime(now) {
		return false, ErrInvalidRun
	}
	if r.state.State == RunCompleted || r.state.State == RunCancelled {
		return false, nil
	}
	r.state.State = RunCancelled
	r.state.CompletedAt = maxRunTime(r.state.CreatedAt, now)
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return true, nil
}

func (r *Run) RecoverExhaustedFetch(
	expectedJobID int64,
	resultID uuid.UUID,
	hash [32]byte,
	now time.Time,
) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if resultID == uuid.Nil() || expectedJobID < 0 || !validRunTime(now) {
		return false, ErrInvalidResult
	}
	if r.state.State == RunCancelled {
		return false, ErrRunCancelled
	}
	if r.state.ExtractJobID != expectedJobID {
		return false, ErrStaleExecution
	}
	if r.state.ResultID != uuid.Nil() {
		if r.state.ResultID != resultID || r.state.ResultHash != hash || r.state.ResultOutcome != OutcomeFailed {
			return false, ErrResultConflict
		}
		return false, nil
	}
	if r.state.State != RunPending || r.state.FetchAttempts != MaxFetchAttempts {
		return false, ErrStaleAttempt
	}
	if r.state.LastAttemptNumber == math.MaxInt64 {
		return false, ErrInvalidAttempt
	}
	r.state.State = RunResultPending
	r.state.ResultID, r.state.ResultHash, r.state.ResultOutcome = resultID, hash, OutcomeFailed
	r.state.ActiveAttempt = Attempt{}
	r.state.OperationStarted = false
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return true, nil
}
