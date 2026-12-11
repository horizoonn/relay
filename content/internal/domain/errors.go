package domain

import "errors"

var (
	ErrInvalidItem                = errors.New("invalid item")
	ErrInvalidSource              = errors.New("invalid source")
	ErrInvalidReviewStatus        = errors.New("invalid review status")
	ErrInvalidDisplayTitle        = errors.New("invalid display title")
	ErrInvalidProcessingState     = errors.New("invalid processing state")
	ErrInvalidSnapshot            = errors.New("invalid enrichment snapshot")
	ErrInvalidProcessingResult    = errors.New("invalid processing result")
	ErrStaleProcessingRun         = errors.New("stale processing run")
	ErrStaleProcessingAttempt     = errors.New("stale processing attempt")
	ErrProcessingResultConflict   = errors.New("processing result conflict")
	ErrProcessingCounterExhausted = errors.New("processing counter exhausted")
)
