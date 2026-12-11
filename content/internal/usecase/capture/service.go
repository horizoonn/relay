package capture

import (
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type Command struct {
	OwnerID        uuid.UUID
	IdempotencyKey string
	CorrelationID  string
	SourceType     domain.SourceType
	URL            string
	Text           string
	Keep           bool
	Later          bool
}

type Result struct {
	ItemID  uuid.UUID
	Outcome Outcome
}

type Service struct {
	items       ItemRepository
	idempotency IdempotencyRepository
	transactor  usecase.Transactor
	processing  ProcessingRepository
	now         func() time.Time
	newID       func() uuid.UUID
}

func NewService(
	items ItemRepository,
	idempotency IdempotencyRepository,
	processing ProcessingRepository,
	transactor usecase.Transactor,
) *Service {
	return &Service{
		items:       items,
		idempotency: idempotency,
		transactor:  transactor,
		processing:  processing,
		now:         time.Now,
		newID:       uuid.New,
	}
}
