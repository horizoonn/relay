package republish

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	Interval     = 5 * time.Minute
	batchTimeout = 15 * time.Second
	batchSize    = 100
)

var ErrItemGone = errors.New("republish item no longer exists")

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

func (s *Service) Batch(ctx context.Context, now time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, batchTimeout)
	defer cancel()
	cutoff := now.Add(-Interval)
	targets, err := s.repo.ListDueRepublish(ctx, cutoff, batchSize)
	if err != nil {
		return 0, err
	}
	count := 0
	var batchErr error
	for _, target := range targets {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return count, errors.Join(batchErr, ctxErr)
		}
		appended := false
		err = s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
			var appendErr error
			appended, appendErr = s.append(ctx, target, cutoff, now)
			return appendErr
		})
		if err != nil {
			if ctx.Err() != nil {
				return count, errors.Join(batchErr, err)
			}
			batchErr = errors.Join(batchErr, err)
			continue
		}
		if appended {
			count++
		}
	}
	return count, batchErr
}

func (s *Service) append(
	ctx context.Context,
	target Target,
	cutoff, now time.Time,
) (bool, error) {
	version, err := s.repo.LockRepublishItem(ctx, target.ItemID)
	if errors.Is(err, ErrItemGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	claimed, err := s.repo.ClaimRepublish(ctx, target, cutoff, now)
	if err != nil || !claimed {
		return false, err
	}
	outboxEvent, err := usecase.NewProcessingRequestedOutbox(
		uuid.New(),
		target.ItemID,
		target.RunID,
		target.Generation,
		version,
		"",
		now,
	)
	if err != nil {
		return false, err
	}
	err = s.repo.AppendOutbox(ctx, outboxEvent)
	return err == nil, err
}
