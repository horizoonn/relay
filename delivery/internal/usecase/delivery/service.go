package delivery

import (
	"time"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

const (
	ReceiptLifetime  = domain.ReceiptLifetime
	MaxActiveClients = 20
	maxClientNameLen = 100
	maxSendKeyLength = 128
	maxInboxLimit    = 50
)

type (
	Cursor          = domain.Cursor
	PendingSnapshot = domain.PendingSnapshot
)

type ItemCard struct {
	Type         string
	DisplayTitle *string
}

type Entry struct {
	Delivery domain.Delivery
	Item     ItemCard
}

type Service struct {
	onAcknowledgement func(time.Duration)
	repo              Repository
	content           Content
	tx                Transactor
	now               func() time.Time
}

func NewService(repo Repository, content Content, tx Transactor) *Service {
	return &Service{
		repo:    repo,
		content: content,
		tx:      tx,
		now:     time.Now,
	}
}

func (s *Service) ObserveAcknowledgement(observer func(time.Duration)) {
	s.onAcknowledgement = observer
}
