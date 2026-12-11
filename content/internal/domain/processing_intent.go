package domain

import (
	"crypto/sha256"
	"fmt"
	"math"
	"slices"
	"time"
	"uuid"
)

type ProcessingIntentState struct {
	ItemID           uuid.UUID
	RunID            uuid.UUID
	Generation       int64
	Status           ProcessingState
	AttemptNo        int64
	AttemptToken     uuid.UUID
	AttemptPhase     ProcessingPhase
	Outcome          ProcessingOutcome
	Limitations      []ProcessingLimitation
	ErrorCode        ProcessingErrorCode
	ResultID         uuid.UUID
	ResultHash       [sha256.Size]byte
	SnapshotDecision SnapshotDecision
	RequestedAt      time.Time
	StartedAt        time.Time
	CompletedAt      time.Time
}

type ProcessingIntent struct {
	state ProcessingIntentState
}

func NewProcessingIntent(itemID, runID uuid.UUID, now time.Time) (ProcessingIntent, error) {
	return RestoreProcessingIntent(ProcessingIntentState{
		ItemID:      itemID,
		RunID:       runID,
		Generation:  1,
		Status:      ProcessingPending,
		RequestedAt: now,
	})
}

func RestoreProcessingIntent(state ProcessingIntentState) (ProcessingIntent, error) {
	intent := ProcessingIntent{state: state}
	if err := intent.Validate(); err != nil {
		return ProcessingIntent{}, err
	}
	intent.state.Limitations = slices.Clone(state.Limitations)
	return intent, nil
}

func (i ProcessingIntent) State() ProcessingIntentState {
	state := i.state
	state.Limitations = slices.Clone(state.Limitations)
	return state
}

func (i ProcessingIntent) Validate() error {
	s := i.state
	if s.ItemID == uuid.Nil() || s.RunID == uuid.Nil() || s.Generation <= 0 || s.RequestedAt.IsZero() ||
		!validProcessingLimitations(s.Limitations) {
		return fmt.Errorf("%w: invalid intent identity, time or limitations", ErrInvalidProcessingState)
	}
	switch s.Status {
	case ProcessingPending:
		if s.AttemptNo != 0 || s.AttemptToken != uuid.Nil() || s.AttemptPhase != "" || !s.StartedAt.IsZero() ||
			!i.hasEmptyResult() {
			return fmt.Errorf("%w: pending intent has execution data", ErrInvalidProcessingState)
		}
	case ProcessingInProgress:
		if err := i.activeAttempt().Validate(); err != nil {
			return err
		}
		if s.StartedAt.IsZero() || !i.hasEmptyResult() {
			return fmt.Errorf("%w: processing intent has invalid timestamps or result", ErrInvalidProcessingState)
		}
	case ProcessingReady, ProcessingFailed:
		return i.validateTerminal()
	default:
		return fmt.Errorf("%w: unknown status", ErrInvalidProcessingState)
	}
	return nil
}

func (i ProcessingIntent) activeAttempt() ProcessingAttempt {
	s := i.state
	return ProcessingAttempt{
		ItemID:     s.ItemID,
		RunID:      s.RunID,
		Generation: s.Generation,
		Number:     s.AttemptNo,
		Token:      s.AttemptToken,
		Phase:      s.AttemptPhase,
	}
}

func (i ProcessingIntent) hasEmptyResult() bool {
	s := i.state
	return s.Outcome == "" && len(s.Limitations) == 0 && s.ErrorCode == "" && s.ResultID == uuid.Nil() &&
		s.ResultHash == ([sha256.Size]byte{}) && s.SnapshotDecision == "" && s.CompletedAt.IsZero()
}

func (i ProcessingIntent) validateTerminal() error {
	s := i.state
	if err := i.activeAttempt().Validate(); err != nil {
		return err
	}
	if s.AttemptPhase != ProcessingDeliver || s.StartedAt.IsZero() || s.CompletedAt.IsZero() ||
		s.ResultID == uuid.Nil() || string(s.Outcome) != string(s.Status) {
		return fmt.Errorf("%w: invalid terminal identity or timestamps", ErrInvalidProcessingState)
	}
	if s.Status == ProcessingReady {
		if s.ErrorCode != "" || (s.SnapshotDecision != SnapshotAccepted && s.SnapshotDecision != SnapshotRetained) {
			return fmt.Errorf("%w: invalid ready receipt", ErrInvalidProcessingState)
		}
	} else if !s.ErrorCode.valid() || (s.SnapshotDecision != SnapshotRetained && s.SnapshotDecision != SnapshotNone) {
		return fmt.Errorf("%w: invalid failed receipt", ErrInvalidProcessingState)
	}
	return nil
}

func (i *ProcessingIntent) Begin(
	attempt ProcessingAttempt,
	now time.Time,
) (ProcessingBeginDecision, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	if err := attempt.Validate(); err != nil {
		return "", err
	}
	if now.IsZero() {
		return "", fmt.Errorf("%w: missing begin timestamp", ErrInvalidProcessingState)
	}
	if !i.matchesRun(attempt) {
		return "", ErrStaleProcessingRun
	}
	if i.state.Status == ProcessingReady || i.state.Status == ProcessingFailed {
		return ProcessingBeginCompleted, nil
	}
	if attempt.Number < i.state.AttemptNo {
		return "", ErrStaleProcessingAttempt
	}
	if attempt.Number == i.state.AttemptNo {
		if attempt != i.activeAttempt() {
			return "", ErrStaleProcessingAttempt
		}
		return ProcessingBeginStarted, nil
	}
	i.state.Status = ProcessingInProgress
	i.state.AttemptNo = attempt.Number
	i.state.AttemptToken = attempt.Token
	i.state.AttemptPhase = attempt.Phase
	if i.state.StartedAt.IsZero() {
		i.state.StartedAt = now
	}
	return ProcessingBeginStarted, nil
}

func (i ProcessingIntent) matchesRun(attempt ProcessingAttempt) bool {
	return attempt.ItemID == i.state.ItemID &&
		attempt.RunID == i.state.RunID &&
		attempt.Generation == i.state.Generation
}

func (i *ProcessingIntent) Retry(runID uuid.UUID, now time.Time) (ProcessingRetryDecision, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	decision, err := i.state.Status.RetryDecision(i.state.Limitations)
	if err != nil || decision != ProcessingRetryStart {
		return decision, err
	}
	if runID == uuid.Nil() || runID == i.state.RunID || now.IsZero() {
		return "", fmt.Errorf("%w: retry requires a new run and timestamp", ErrInvalidProcessingState)
	}
	if i.state.Generation == math.MaxInt64 {
		return "", ErrProcessingCounterExhausted
	}
	i.state = ProcessingIntentState{
		ItemID:      i.state.ItemID,
		RunID:       runID,
		Generation:  i.state.Generation + 1,
		Status:      ProcessingPending,
		RequestedAt: now,
	}
	return decision, nil
}

func (i *ProcessingIntent) ApplyResult(
	completion ProcessingCompletion,
	previous *EnrichmentSnapshot,
	now time.Time,
) (ProcessingApplyDecision, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	if err := completion.Attempt.Validate(); err != nil {
		return "", err
	}
	if err := completion.Result.Validate(); err != nil {
		return "", err
	}
	if completion.ResultID == uuid.Nil() || now.IsZero() {
		return "", fmt.Errorf("%w: missing result identity or timestamp", ErrInvalidProcessingResult)
	}
	if !i.matchesRun(completion.Attempt) {
		return "", ErrStaleProcessingRun
	}
	if i.state.Status == ProcessingReady || i.state.Status == ProcessingFailed {
		if completion.ResultID != i.state.ResultID || completion.ResultHash != i.state.ResultHash {
			return "", ErrProcessingResultConflict
		}
		return ProcessingAlreadyApplied, nil
	}
	if completion.Attempt.Phase != ProcessingDeliver || completion.Attempt != i.activeAttempt() {
		return "", ErrStaleProcessingAttempt
	}
	if err := i.validatePreviousSnapshot(previous); err != nil {
		return "", err
	}
	var coverage *EnrichmentCoverage
	if previous != nil {
		coverage = &previous.Result.Coverage
	}
	decision, err := DecideSnapshot(completion.Result.Outcome, completion.Result.Coverage, coverage)
	if err != nil {
		return "", err
	}
	i.state.Status = ProcessingState(completion.Result.Outcome)
	i.state.Outcome = completion.Result.Outcome
	i.state.Limitations = slices.Clone(completion.Result.Limitations)
	i.state.ErrorCode = completion.Result.ErrorCode
	i.state.ResultID = completion.ResultID
	i.state.ResultHash = completion.ResultHash
	i.state.SnapshotDecision = decision
	i.state.CompletedAt = now
	return ProcessingApplied, nil
}

func (i ProcessingIntent) validatePreviousSnapshot(previous *EnrichmentSnapshot) error {
	if previous == nil {
		return nil
	}
	if err := previous.Validate(); err != nil {
		return err
	}
	if previous.ItemID != i.state.ItemID || previous.Generation > i.state.Generation {
		return fmt.Errorf("%w: snapshot belongs to another item or future generation", ErrInvalidSnapshot)
	}
	return nil
}

func (i ProcessingIntent) DeletionGeneration() (int64, error) {
	if err := i.Validate(); err != nil {
		return 0, err
	}
	if i.state.Generation == math.MaxInt64 {
		return 0, ErrProcessingCounterExhausted
	}
	return i.state.Generation + 1, nil
}
