package retention

import (
	"context"
	"time"

	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	Period       = 30 * 24 * time.Hour
	ReceiptGrace = time.Hour
	BatchSize    = 100
	batchTimeout = 5 * time.Second
)

type Service struct {
	repo Repository
	tx   usecase.Transactor
}

func NewService(repo Repository, tx usecase.Transactor) *Service {
	return &Service{
		repo: repo,
		tx:   tx,
	}
}

func (s *Service) Batch(ctx context.Context, now time.Time) (Stats, error) {
	ctx, cancel := context.WithTimeout(ctx, batchTimeout)
	defer cancel()
	var stats Stats
	err := s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		var err error
		stats.RetryReceipts, err = s.repo.DeleteExpiredRetryReceipts(ctx, now.Add(-ReceiptGrace), BatchSize)
		if err != nil {
			return err
		}
		stats.Published, err = s.repo.DeletePublishedOutbox(ctx, now.Add(-Period), BatchSize)
		if err != nil {
			return err
		}
		stats.Tombstones, err = s.repo.DeleteExpiredItemTombstones(ctx, now.Add(-Period), BatchSize)
		return err
	})
	if err != nil {
		return Stats{}, err
	}
	return stats, nil
}
