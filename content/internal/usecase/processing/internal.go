package processing

import (
	"context"
	"crypto/sha256"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type InternalItemRepository interface {
	GetProcessingItemForUpdate(ctx context.Context, itemID uuid.UUID) (domain.Item, error)
}

type InternalRepository interface {
	GetProcessingIntentForUpdate(
		ctx context.Context,
		itemID uuid.UUID,
	) (domain.ProcessingIntent, error)
	UpdateProcessingIntent(ctx context.Context, intent domain.ProcessingIntent) error
	GetEnrichmentSnapshot(ctx context.Context, itemID uuid.UUID) (domain.EnrichmentSnapshot, error)
	SaveEnrichmentSnapshot(ctx context.Context, snapshot domain.EnrichmentSnapshot) error
	NextItemEventVersion(ctx context.Context, ownerID, itemID uuid.UUID) (int64, error)
	AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error
	ListProcessingStates(ctx context.Context, itemIDs []uuid.UUID) ([]StateRecord, error)
}

type InternalService struct {
	items      InternalItemRepository
	repository InternalRepository
	transactor usecase.Transactor
	now        func() time.Time
	newID      func() uuid.UUID
}

func NewInternalService(
	items InternalItemRepository,
	repository InternalRepository,
	transactor usecase.Transactor,
) *InternalService {
	return &InternalService{
		items:      items,
		repository: repository,
		transactor: transactor,
		now:        time.Now,
		newID:      uuid.New,
	}
}

type Target struct {
	ItemID, RunID uuid.UUID
	Generation    int64
}

func (t Target) Valid() bool {
	return t.ItemID != uuid.Nil() && t.RunID != uuid.Nil() && t.Generation > 0
}

type TerminalReceipt struct {
	ResultID         uuid.UUID
	ResultHash       [sha256.Size]byte
	Outcome          domain.ProcessingOutcome
	SnapshotDecision domain.SnapshotDecision
}

type BeginStatus string

const (
	BeginStarted      BeginStatus = "started"
	BeginCompleted    BeginStatus = "already_completed"
	BeginStaleRun     BeginStatus = "stale_generation"
	BeginStaleAttempt BeginStatus = "stale_attempt"
)

type BeginResult struct {
	Status           BeginStatus
	CurrentAttemptNo int64
	Source           *domain.Source
	Receipt          *TerminalReceipt
}

type StaleReason string

const (
	StaleRun     StaleReason = "run"
	StaleAttempt StaleReason = "attempt"
)

type ApplyCommand struct {
	Completion    domain.ProcessingCompletion
	CorrelationID string
}

type ApplyResult struct {
	Decision         domain.ProcessingApplyDecision
	SnapshotDecision domain.SnapshotDecision
	StaleReason      StaleReason
}

type TargetStatus string

const (
	TargetCurrent  TargetStatus = "current"
	TargetObsolete TargetStatus = "obsolete"
	TargetNotFound TargetStatus = "not_found"
)

type StateRecord struct {
	ItemID           uuid.UUID
	RunID            uuid.UUID
	Generation       int64
	State            domain.ProcessingState
	CurrentAttemptNo int64
	Receipt          *TerminalReceipt
}

type TargetState struct {
	Target           Target
	Status           TargetStatus
	State            domain.ProcessingState
	CurrentAttemptNo int64
	Receipt          *TerminalReceipt
}

func terminalReceipt(s domain.ProcessingIntentState) *TerminalReceipt {
	if s.Status != domain.ProcessingReady && s.Status != domain.ProcessingFailed {
		return nil
	}
	return &TerminalReceipt{
		ResultID:         s.ResultID,
		ResultHash:       s.ResultHash,
		Outcome:          s.Outcome,
		SnapshotDecision: s.SnapshotDecision,
	}
}
