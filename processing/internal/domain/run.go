package domain

import (
	"errors"
	"time"
	"uuid"
)

const (
	MaxUnfinishedRuns   = 1000
	MaxRunScanBatch     = 100
	OperationExtractWeb = "extract_web"
)

type RunState string

const (
	RunPending       RunState = "pending"
	RunResultPending RunState = "result_pending"
	RunCompleted     RunState = "completed"
	RunCancelled     RunState = "cancelled"
)

var (
	ErrInvalidRun     = errors.New("invalid processing run")
	ErrRunConflict    = errors.New("processing run identity conflict")
	ErrRunCancelled   = errors.New("processing target deleted")
	ErrBacklogFull    = errors.New("processing backlog full")
	ErrInvalidRunScan = errors.New("invalid unfinished run scan")
)

type Target struct {
	ItemID     uuid.UUID
	RunID      uuid.UUID
	Generation int64
}

type Receipt struct {
	ID      uuid.UUID
	Hash    [32]byte
	Outcome Outcome
}

type RunScanCandidate struct {
	Target
	State     RunState
	CreatedAt time.Time
}

type RunScanCursor struct {
	CreatedAt time.Time
	RunID     uuid.UUID
}

type RunScanParams struct {
	CreatedThrough time.Time
	After          *RunScanCursor
	Limit          int
}

func (p RunScanParams) Validate() error {
	if p.Limit < 1 || p.Limit > MaxRunScanBatch || !validRunTime(p.CreatedThrough) {
		return ErrInvalidRunScan
	}
	if p.After != nil &&
		(p.After.RunID == uuid.Nil() ||
			!validRunTime(p.After.CreatedAt) ||
			p.After.CreatedAt.After(p.CreatedThrough)) {
		return ErrInvalidRunScan
	}
	return nil
}

type RunScanPage struct {
	Runs []RunScanCandidate
	Next *RunScanCursor
}

type RetentionStats struct {
	Inbox         int64
	Runs          int64
	Cancellations int64
}

type Run struct {
	state RunSnapshot
}

type RunSnapshot struct {
	ID                uuid.UUID
	ItemID            uuid.UUID
	Generation        int64
	Operation         string
	State             RunState
	ExtractJobID      int64
	DeliveryJobID     int64
	LastAttemptNumber int64
	ActiveAttempt     Attempt
	OperationStarted  bool
	FetchAttempts     int
	DeliveryAttempts  int64
	ResultID          uuid.UUID
	ResultHash        [32]byte
	ResultOutcome     Outcome
	CreatedAt         time.Time
	UpdatedAt         time.Time
	CompletedAt       time.Time
}

func NewRun(id, itemID uuid.UUID, generation int64, now time.Time) (Run, error) {
	if !now.IsZero() {
		now = now.UTC().Truncate(time.Microsecond)
	}
	return RestoreRun(RunSnapshot{
		ID:         id,
		ItemID:     itemID,
		Generation: generation,
		Operation:  OperationExtractWeb,
		State:      RunPending,
		CreatedAt:  now,
		UpdatedAt:  now,
	})
}

func RestoreRun(snapshot RunSnapshot) (Run, error) {
	run := Run{state: snapshot}
	if err := run.Validate(); err != nil {
		return Run{}, err
	}
	return run, nil
}

func (r Run) Validate() error {
	if r.state.ID == uuid.Nil() ||
		r.state.ItemID == uuid.Nil() ||
		r.state.Generation <= 0 ||
		r.state.Operation != OperationExtractWeb ||
		r.state.ExtractJobID < 0 ||
		r.state.DeliveryJobID < 0 ||
		!validRunTime(r.state.CreatedAt) ||
		!validRunTime(r.state.UpdatedAt) ||
		r.state.UpdatedAt.Before(r.state.CreatedAt) {
		return ErrInvalidRun
	}
	if err := r.validateAttempt(); err != nil {
		return err
	}
	if err := r.validateCounters(); err != nil {
		return err
	}
	if err := r.validateReceipt(); err != nil {
		return err
	}
	switch r.state.State {
	case RunPending, RunResultPending:
		if !r.state.CompletedAt.IsZero() {
			return ErrInvalidRun
		}
	case RunCompleted, RunCancelled:
		if !validRunTime(r.state.CompletedAt) || r.state.CompletedAt.Before(r.state.CreatedAt) {
			return ErrInvalidRun
		}
	default:
		return ErrInvalidRun
	}
	return nil
}

func (r Run) ValidateForCreation() error {
	if err := r.Validate(); err != nil {
		return err
	}
	s := r.state
	if s.State != RunPending || s.ExtractJobID != 0 || s.DeliveryJobID != 0 || s.LastAttemptNumber != 0 ||
		s.ActiveAttempt != (Attempt{}) ||
		s.FetchAttempts != 0 ||
		s.DeliveryAttempts != 0 ||
		s.OperationStarted {
		return ErrInvalidRun
	}
	return nil
}

func (r Run) validateAttempt() error {
	if r.state.LastAttemptNumber < 0 {
		return ErrInvalidRun
	}
	if r.state.ActiveAttempt != (Attempt{}) {
		if r.state.ActiveAttempt.RunID != r.state.ID ||
			r.state.ActiveAttempt.Number != r.state.LastAttemptNumber ||
			r.state.ActiveAttempt.Validate() != nil {
			return ErrInvalidRun
		}
		jobID := r.state.ExtractJobID
		if r.state.ActiveAttempt.Phase == PhaseDeliver {
			jobID = r.state.DeliveryJobID
		}
		if jobID != r.state.ActiveAttempt.Execution.JobID {
			return ErrInvalidRun
		}
	}
	return nil
}

func (r Run) validateCounters() error {
	if r.state.FetchAttempts < 0 || r.state.FetchAttempts > MaxFetchAttempts || r.state.DeliveryAttempts < 0 {
		return ErrInvalidRun
	}
	if r.state.OperationStarted {
		if r.state.ActiveAttempt.Number == 0 {
			return ErrInvalidRun
		}
		if (r.state.ActiveAttempt.Phase == PhaseExtract && r.state.FetchAttempts == 0) ||
			(r.state.ActiveAttempt.Phase == PhaseDeliver && r.state.DeliveryAttempts == 0) {
			return ErrInvalidRun
		}
	}
	return nil
}

func (r Run) validateReceipt() error {
	if r.state.ResultID == uuid.Nil() {
		if r.state.ResultHash != ([32]byte{}) ||
			r.state.ResultOutcome != "" ||
			r.state.State == RunResultPending ||
			r.state.State == RunCompleted ||
			r.state.DeliveryJobID != 0 || r.state.ActiveAttempt.Phase == PhaseDeliver {
			return ErrInvalidRun
		}
	} else if r.state.ResultOutcome != OutcomeReady && r.state.ResultOutcome != OutcomeFailed {
		return ErrInvalidRun
	}
	if r.state.State == RunPending && r.state.ResultID != uuid.Nil() {
		return ErrInvalidRun
	}
	return nil
}

func validRunTime(t time.Time) bool {
	year := t.UTC().Year()
	return !t.IsZero() && year >= 1 && year <= 9999
}

func ValidRunTime(t time.Time) bool {
	return validRunTime(t)
}

func maxRunTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (r Run) Snapshot() RunSnapshot    { return r.state }
func (r Run) ID() uuid.UUID            { return r.state.ID }
func (r Run) ItemID() uuid.UUID        { return r.state.ItemID }
func (r Run) Generation() int64        { return r.state.Generation }
func (r Run) Operation() string        { return r.state.Operation }
func (r Run) State() RunState          { return r.state.State }
func (r Run) ExtractJobID() int64      { return r.state.ExtractJobID }
func (r Run) DeliveryJobID() int64     { return r.state.DeliveryJobID }
func (r Run) LastAttemptNumber() int64 { return r.state.LastAttemptNumber }
func (r Run) ActiveAttempt() Attempt   { return r.state.ActiveAttempt }
func (r Run) OperationStarted() bool   { return r.state.OperationStarted }
func (r Run) FetchAttempts() int       { return r.state.FetchAttempts }
func (r Run) DeliveryAttempts() int64  { return r.state.DeliveryAttempts }
func (r Run) ResultID() uuid.UUID      { return r.state.ResultID }
func (r Run) ResultHash() [32]byte     { return r.state.ResultHash }
func (r Run) ResultOutcome() Outcome   { return r.state.ResultOutcome }
func (r Run) CreatedAt() time.Time     { return r.state.CreatedAt }
func (r Run) UpdatedAt() time.Time     { return r.state.UpdatedAt }
func (r Run) CompletedAt() time.Time   { return r.state.CompletedAt }
func (r Run) Target() Target {
	return Target{ItemID: r.state.ItemID, RunID: r.state.ID, Generation: r.state.Generation}
}
