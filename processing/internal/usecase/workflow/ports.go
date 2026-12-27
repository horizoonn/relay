package workflow

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

var (
	ErrTargetNotFound       = errors.New("processing target not found")
	ErrContentUnavailable   = errors.New("content unavailable")
	ErrContentConfiguration = errors.New("content service configuration error")
	ErrInvalidResponse      = errors.New("invalid content response")
	ErrResultRejected       = errors.New("content rejected result identity")
)

type Work struct {
	RunID     uuid.UUID
	Execution domain.Execution
	Phase     domain.Phase
}

type BeginStatus string

const (
	BeginStarted      BeginStatus = "started"
	BeginCompleted    BeginStatus = "completed"
	BeginObsolete     BeginStatus = "obsolete"
	BeginStaleAttempt BeginStatus = "stale_attempt"
)

type BeginResult struct {
	Status         BeginStatus
	CurrentAttempt int64
	OriginalURL    string
	Receipt        domain.Receipt
}

type ApplyStatus string

const (
	ApplyAccepted     ApplyStatus = "accepted"
	ApplyObsolete     ApplyStatus = "obsolete"
	ApplyStaleAttempt ApplyStatus = "stale_attempt"
)

type Content interface {
	Begin(context.Context, domain.Target, domain.Attempt) (BeginResult, error)
	Apply(context.Context, domain.Target, domain.Attempt, domain.StoredResult) (ApplyStatus, error)
}

type Transaction interface {
	GetRun(ctx context.Context, runID uuid.UUID) (domain.Run, error)
	ReserveAttempt(
		ctx context.Context,
		runID uuid.UUID,
		phase domain.Phase,
		execution domain.Execution,
		contentFloor int64,
	) (domain.Run, domain.Attempt, error)
	StartOperation(ctx context.Context, attempt domain.Attempt) (bool, error)
	SaveResult(
		ctx context.Context,
		attempt domain.Attempt,
		resultID uuid.UUID,
		result domain.Result,
		at time.Time,
	) (bool, error)
	GetResult(ctx context.Context, runID uuid.UUID) (domain.StoredResult, error)
	RecordResultRejection(ctx context.Context, attempt domain.Attempt) (int, error)
	InsertDelivery(ctx context.Context, runID uuid.UUID) (int64, error)
	BindDeliveryJob(ctx context.Context, attempt domain.Attempt, jobID int64) error
	CompleteAcknowledged(
		ctx context.Context,
		attempt domain.Attempt,
		receipt domain.Receipt,
		at time.Time,
	) error
	CompleteJob(
		ctx context.Context,
		runID uuid.UUID,
		phase domain.Phase,
		execution domain.Execution,
	) error
	CancelRun(ctx context.Context, runID uuid.UUID, at time.Time) (bool, error)
	CancelJob(ctx context.Context, runID uuid.UUID, phase domain.Phase, jobID int64) error
}

type Store interface {
	WithinTransaction(ctx context.Context, fn func(context.Context, Transaction) error) error
}

type Fetcher interface {
	Fetch(context.Context, string) (domain.WebDocument, error)
}

type Parser interface {
	Parse(context.Context, string, []byte) (domain.Result, error)
}

type Result struct {
	RetryAfter             time.Duration
	ParserFailureExhausted bool
}
