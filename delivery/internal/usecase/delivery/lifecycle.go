package delivery

import (
	"context"
	"time"
	"uuid"
)

type Lifecycle struct {
	repo    LifecycleRepository
	content ItemStates
	tx      Transactor
	now     func() time.Time
}

func NewLifecycle(repo LifecycleRepository, content ItemStates, tx Transactor) *Lifecycle {
	return &Lifecycle{
		repo:    repo,
		content: content,
		tx:      tx,
		now:     time.Now,
	}
}

func (l *Lifecycle) ApplyDeletion(
	ctx context.Context,
	itemID uuid.UUID,
	version int64,
	deletedAt time.Time,
) error {
	return l.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if err := l.repo.LockItem(ctx, itemID); err != nil {
			return err
		}
		return l.repo.CancelItem(ctx, itemID, version, deletedAt, l.now().UTC())
	})
}

func (l *Lifecycle) Quarantine(ctx context.Context, partition int32, offset int64) error {
	return l.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		return l.repo.QuarantineLifecycle(ctx, partition, offset, l.now().UTC())
	})
}

func (l *Lifecycle) ReconcilePage(ctx context.Context, after uuid.UUID) (uuid.UUID, bool, error) {
	const batchSize = 50
	ids, err := l.repo.ListActiveItemIDs(ctx, after, batchSize)
	if err != nil || len(ids) == 0 {
		return after, true, err
	}
	missing, err := l.content.MissingItems(ctx, ids)
	if err != nil {
		return after, false, err
	}
	for _, id := range missing {
		if err := l.ApplyDeletion(ctx, id, 0, l.now().UTC()); err != nil {
			return after, false, err
		}
	}
	return ids[len(ids)-1], len(ids) < batchSize, nil
}
