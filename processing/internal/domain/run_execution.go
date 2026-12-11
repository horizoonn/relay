package domain

import (
	"errors"
	"math"
	"time"
	"uuid"
)

const MaxFetchAttempts = 3

var ErrFetchBudgetExhausted = errors.New("fetch budget exhausted")

func (r Run) CheckExecution(phase Phase, execution Execution) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if execution.Validate() != nil || (phase != PhaseExtract && phase != PhaseDeliver) {
		return ErrInvalidAttempt
	}
	if r.state.State != RunPending && r.state.State != RunResultPending {
		return ErrStaleAttempt
	}
	jobID := r.state.ExtractJobID
	if phase == PhaseDeliver {
		jobID = r.state.DeliveryJobID
	}
	if jobID != execution.JobID {
		return ErrStaleExecution
	}
	return nil
}

func (r *Run) ReserveAttempt(
	phase Phase,
	execution Execution,
	contentFloor int64,
	token uuid.UUID,
	now time.Time,
) (Attempt, bool, error) {
	if err := r.Validate(); err != nil {
		return Attempt{}, false, err
	}
	if execution.Validate() != nil || contentFloor < 0 || !validRunTime(now) || (phase != PhaseExtract && phase != PhaseDeliver) {
		return Attempt{}, false, ErrInvalidAttempt
	}
	if (phase == PhaseExtract && r.state.State != RunPending) || (phase == PhaseDeliver && r.state.State != RunResultPending) {
		return Attempt{}, false, ErrStaleAttempt
	}
	jobID := r.state.ExtractJobID
	if phase == PhaseDeliver {
		jobID = r.state.DeliveryJobID
	}
	if jobID != execution.JobID {
		return Attempt{}, false, ErrStaleExecution
	}
	previous := r.state.ActiveAttempt
	sameExecution := previous.Phase == phase && previous.Execution.Equal(execution)
	if previous.Number > contentFloor && sameExecution {
		return previous, false, nil
	}
	number, err := NextAttemptNumber(r.state.LastAttemptNumber, contentFloor)
	if err != nil {
		return Attempt{}, false, err
	}
	if token == uuid.Nil() {
		return Attempt{}, false, ErrInvalidAttempt
	}
	attempt := Attempt{
		RunID:     r.state.ID,
		Number:    number,
		Token:     token,
		Phase:     phase,
		Execution: execution,
	}
	r.state.LastAttemptNumber, r.state.ActiveAttempt = number, attempt
	r.state.OperationStarted = r.state.OperationStarted && sameExecution
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return attempt, true, nil
}

func (r *Run) StartOperation(attempt Attempt) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if err := attempt.Validate(); err != nil {
		return false, err
	}
	if !r.state.ActiveAttempt.Equal(attempt) {
		return false, ErrStaleAttempt
	}
	if (attempt.Phase == PhaseExtract && r.state.State != RunPending) ||
		(attempt.Phase == PhaseDeliver && r.state.State != RunResultPending) {
		return false, ErrStaleAttempt
	}
	if r.state.OperationStarted {
		return false, nil
	}
	switch attempt.Phase {
	case PhaseExtract:
		if r.state.FetchAttempts >= MaxFetchAttempts {
			return false, ErrFetchBudgetExhausted
		}
		r.state.FetchAttempts++
	case PhaseDeliver:
		if r.state.DeliveryAttempts == math.MaxInt64 {
			return false, ErrInvalidRun
		}
		r.state.DeliveryAttempts++
	}
	r.state.OperationStarted = true
	return true, nil
}

func (r *Run) AcceptResult(
	attempt Attempt,
	id uuid.UUID,
	hash [32]byte,
	outcome Outcome,
	now time.Time,
) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if attempt.Validate() != nil ||
		attempt.Phase != PhaseExtract ||
		id == uuid.Nil() ||
		!validRunTime(now) ||
		(outcome != OutcomeReady && outcome != OutcomeFailed) {
		return false, ErrInvalidResult
	}
	if !r.state.ActiveAttempt.Equal(attempt) {
		return false, ErrStaleAttempt
	}
	if r.state.ResultID != uuid.Nil() {
		if r.state.ResultID != id || r.state.ResultHash != hash || r.state.ResultOutcome != outcome {
			return false, ErrResultConflict
		}
		return false, nil
	}
	if r.state.State != RunPending {
		return false, ErrStaleAttempt
	}
	r.state.ResultID, r.state.ResultHash, r.state.ResultOutcome = id, hash, outcome
	r.state.State, r.state.UpdatedAt = RunResultPending, maxRunTime(r.state.UpdatedAt, now)
	return true, nil
}

func (r *Run) BindJob(phase Phase, id int64, now time.Time) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if id <= 0 || !validRunTime(now) || (phase != PhaseExtract && phase != PhaseDeliver) {
		return false, ErrInvalidAttempt
	}
	current, state := r.state.ExtractJobID, RunPending
	if phase == PhaseDeliver {
		current, state = r.state.DeliveryJobID, RunResultPending
	}
	if r.state.State != state || (current != 0 && current != id) {
		return false, ErrStaleAttempt
	}
	if current == id {
		return false, nil
	}
	if phase == PhaseExtract {
		r.state.ExtractJobID = id
	} else {
		r.state.DeliveryJobID = id
	}
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return true, nil
}

func (r *Run) BindRecoveredDelivery(
	resultID uuid.UUID,
	hash [32]byte,
	jobID int64,
	now time.Time,
) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}
	if r.state.State != RunResultPending || r.state.ActiveAttempt != (Attempt{}) || r.state.ResultOutcome != OutcomeFailed ||
		(r.state.DeliveryJobID != 0 && r.state.DeliveryJobID != jobID) {
		return false, ErrStaleAttempt
	}
	if r.state.ResultID != resultID || r.state.ResultHash != hash {
		return false, ErrResultConflict
	}
	return r.BindJob(PhaseDeliver, jobID, now)
}

func (r Run) CheckJobReplacement(phase Phase, expectedJobID int64) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if expectedJobID < 0 || (phase != PhaseExtract && phase != PhaseDeliver) {
		return ErrInvalidAttempt
	}
	if r.state.State == RunCancelled {
		return ErrRunCancelled
	}
	jobID, state := r.state.ExtractJobID, RunPending
	if phase == PhaseDeliver {
		jobID, state = r.state.DeliveryJobID, RunResultPending
	}
	if r.state.State != state {
		return ErrStaleAttempt
	}
	if jobID != expectedJobID {
		return ErrStaleExecution
	}
	if r.state.LastAttemptNumber == math.MaxInt64 {
		return ErrInvalidAttempt
	}
	if phase == PhaseExtract && r.state.FetchAttempts >= MaxFetchAttempts {
		return ErrFetchBudgetExhausted
	}
	if phase == PhaseDeliver && r.state.DeliveryAttempts == math.MaxInt64 {
		return ErrInvalidRun
	}
	return nil
}

func (r *Run) ReplaceJob(phase Phase, expectedJobID, newJobID int64, now time.Time) error {
	if err := r.CheckJobReplacement(phase, expectedJobID); err != nil {
		return err
	}
	if newJobID <= 0 || newJobID == expectedJobID || !validRunTime(now) {
		return ErrInvalidAttempt
	}
	if phase == PhaseExtract {
		r.state.ExtractJobID = newJobID
	} else {
		r.state.DeliveryJobID = newJobID
	}
	r.state.ActiveAttempt = Attempt{}
	r.state.OperationStarted = false
	r.state.UpdatedAt = maxRunTime(r.state.UpdatedAt, now)
	return nil
}
