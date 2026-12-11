package processing

import (
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type Service struct {
	items      ItemRepository
	repository Repository
	transactor usecase.Transactor
	now        func() time.Time
	newID      func() uuid.UUID
}

func NewService(items ItemRepository, repository Repository, transactor usecase.Transactor) *Service {
	return &Service{
		items:      items,
		repository: repository,
		transactor: transactor,
		now:        time.Now,
		newID:      uuid.New,
	}
}
