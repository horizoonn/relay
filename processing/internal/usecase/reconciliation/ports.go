package reconciliation

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

var ErrInvalidStates = errors.New("invalid authoritative states")

type Status string

const (
	Current  Status = "current"
	Obsolete Status = "obsolete"
	NotFound Status = "not_found"
)

type State struct {
	domain.Target
	Status  Status
	Receipt *domain.Receipt
}

type Content interface {
	States(context.Context, []domain.Target) ([]State, error)
}

type Store interface {
	ScanUnfinishedRuns(context.Context, domain.RunScanParams) (domain.RunScanPage, error)
	WithinTransaction(context.Context, func(context.Context, Transaction) error) error
}

type Transaction interface {
	LockRun(context.Context, uuid.UUID) (domain.Run, error)
	CancelRun(context.Context, uuid.UUID, time.Time) (bool, error)
	CompleteReconciled(context.Context, uuid.UUID, domain.Receipt, time.Time) error
	CancelJob(context.Context, uuid.UUID, domain.Phase, int64) error
	LockJobReplacement(context.Context, uuid.UUID, domain.Phase, int64) error
	InsertExtract(context.Context, uuid.UUID) (int64, error)
	InsertDelivery(context.Context, uuid.UUID) (int64, error)
	ReplaceJob(context.Context, uuid.UUID, domain.Phase, int64, int64, time.Time) error
	SaveExhaustedFetchResult(context.Context, uuid.UUID, int64, uuid.UUID, time.Time) (bool, error)
	GetResult(context.Context, uuid.UUID) (domain.StoredResult, error)
	BindRecoveredDeliveryJob(context.Context, uuid.UUID, uuid.UUID, [32]byte, int64) error
}
