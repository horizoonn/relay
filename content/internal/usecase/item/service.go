package item

import (
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type Service struct {
	repository Repository
	transactor usecase.Transactor
	processing ProcessingRepository
	now        func() time.Time
	newID      func() uuid.UUID
}

func NewService(
	repository Repository,
	processing ProcessingRepository,
	transactor usecase.Transactor,
) *Service {
	return &Service{
		repository: repository,
		transactor: transactor,
		processing: processing,
		newID:      uuid.New,
		now:        time.Now,
	}
}
