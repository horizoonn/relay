package domain

import "fmt"

type ProcessingState string

const (
	ProcessingPending    ProcessingState = "pending"
	ProcessingInProgress ProcessingState = "processing"
	ProcessingReady      ProcessingState = "ready"
	ProcessingFailed     ProcessingState = "failed"
)

type ProcessingOutcome string

const (
	ProcessingOutcomeReady  ProcessingOutcome = "ready"
	ProcessingOutcomeFailed ProcessingOutcome = "failed"
)

type ProcessingLimitation string

const (
	LimitationParserTimeout ProcessingLimitation = "parser_timeout"
	LimitationParserError   ProcessingLimitation = "parser_error"
	LimitationBodyRejected  ProcessingLimitation = "body_rejected"
	LimitationTextTruncated ProcessingLimitation = "text_truncated"
)

func (l ProcessingLimitation) valid() bool {
	switch l {
	case LimitationParserTimeout, LimitationParserError, LimitationBodyRejected, LimitationTextTruncated:
		return true
	default:
		return false
	}
}

func validProcessingLimitations(limitations []ProcessingLimitation) bool {
	if len(limitations) > 4 {
		return false
	}
	seen := make(map[ProcessingLimitation]struct{}, len(limitations))
	for _, limitation := range limitations {
		if !limitation.valid() {
			return false
		}
		if _, duplicate := seen[limitation]; duplicate {
			return false
		}
		seen[limitation] = struct{}{}
	}
	return true
}

type ProcessingRetryDecision string

const (
	ProcessingRetryStart    ProcessingRetryDecision = "start"
	ProcessingRetryCoalesce ProcessingRetryDecision = "coalesce"
	ProcessingRetryReject   ProcessingRetryDecision = "reject"
)

func (s ProcessingState) RetryDecision(
	limitations []ProcessingLimitation,
) (ProcessingRetryDecision, error) {
	if !validProcessingLimitations(limitations) {
		return "", fmt.Errorf("%w: unknown or duplicate limitation", ErrInvalidProcessingState)
	}

	switch s {
	case ProcessingPending, ProcessingInProgress:
		if len(limitations) != 0 {
			return "", fmt.Errorf("%w: active run has limitations", ErrInvalidProcessingState)
		}
		return ProcessingRetryCoalesce, nil
	case ProcessingFailed:
		return ProcessingRetryStart, nil
	case ProcessingReady:
		if len(limitations) != 0 {
			return ProcessingRetryStart, nil
		}
		return ProcessingRetryReject, nil
	default:
		return "", fmt.Errorf("%w: unknown state", ErrInvalidProcessingState)
	}
}
