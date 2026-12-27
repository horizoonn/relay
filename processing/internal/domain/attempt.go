package domain

import (
	"errors"
	"math"
	"time"
	"uuid"
)

const MaxResultRejections = 5

type Phase string

const (
	PhaseExtract Phase = "extract"
	PhaseDeliver Phase = "deliver"
)

var (
	ErrInvalidAttempt           = errors.New("invalid processing attempt")
	ErrStaleExecution           = errors.New("stale queue execution")
	ErrStaleAttempt             = errors.New("stale processing attempt")
	ErrResultConflict           = errors.New("processing result identity conflict")
	ErrResultQuarantined        = errors.New("stored processing result is quarantined")
	ErrCorruptResult            = errors.New("invalid stored processing result")
	ErrJobRunnable              = errors.New("native job can still run")
	ErrInvalidNativeJobIdentity = errors.New("native job identity mismatch")
)

type Execution struct {
	JobID       int64
	Attempt     int
	AttemptedAt time.Time
}

func (e Execution) Validate() error {
	if e.JobID <= 0 || e.Attempt <= 0 || e.Attempt > math.MaxInt16 || !validRunTime(e.AttemptedAt) {
		return ErrInvalidAttempt
	}
	return nil
}

func (e Execution) Equal(other Execution) bool {
	return e.JobID == other.JobID && e.Attempt == other.Attempt && e.AttemptedAt.Equal(other.AttemptedAt)
}

type Attempt struct {
	RunID     uuid.UUID
	Number    int64
	Token     uuid.UUID
	Phase     Phase
	Execution Execution
}

func (a Attempt) Validate() error {
	if a.RunID == uuid.Nil() || a.Number <= 0 || a.Token == uuid.Nil() || (a.Phase != PhaseExtract && a.Phase != PhaseDeliver) {
		return ErrInvalidAttempt
	}
	return a.Execution.Validate()
}

func (a Attempt) Equal(other Attempt) bool {
	return a.RunID == other.RunID &&
		a.Number == other.Number &&
		a.Token == other.Token &&
		a.Phase == other.Phase &&
		a.Execution.Equal(other.Execution)
}

func NextAttemptNumber(local, content int64) (int64, error) {
	if local < 0 || content < 0 || max(local, content) == math.MaxInt64 {
		return 0, ErrInvalidAttempt
	}
	return max(local, content) + 1, nil
}
