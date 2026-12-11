package domain

import (
	"crypto/sha256"
	"fmt"
	"uuid"
)

type ProcessingPhase string

const (
	ProcessingExtract ProcessingPhase = "extract"
	ProcessingDeliver ProcessingPhase = "deliver"
)

type ProcessingAttempt struct {
	ItemID     uuid.UUID
	RunID      uuid.UUID
	Generation int64
	Number     int64
	Token      uuid.UUID
	Phase      ProcessingPhase
}

func (a ProcessingAttempt) Validate() error {
	if a.ItemID == uuid.Nil() || a.RunID == uuid.Nil() || a.Token == uuid.Nil() ||
		a.Generation <= 0 || a.Number <= 0 ||
		(a.Phase != ProcessingExtract && a.Phase != ProcessingDeliver) {
		return fmt.Errorf("%w: invalid attempt identity or phase", ErrInvalidProcessingState)
	}
	return nil
}

type ProcessingBeginDecision string

const (
	ProcessingBeginStarted   ProcessingBeginDecision = "started"
	ProcessingBeginCompleted ProcessingBeginDecision = "already_completed"
)

type ProcessingApplyDecision string

const (
	ProcessingApplied        ProcessingApplyDecision = "applied"
	ProcessingAlreadyApplied ProcessingApplyDecision = "already_applied"
)

type ProcessingCompletion struct {
	Attempt    ProcessingAttempt
	ResultID   uuid.UUID
	ResultHash [sha256.Size]byte
	Result     ProcessingResult
}
