package ingestion

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type Transaction interface {
	RecordInbox(context.Context, domain.InboxReceipt) (bool, error)
	CreateRun(context.Context, domain.Run) (bool, error)
	InsertExtract(context.Context, uuid.UUID) (int64, error)
	BindExtractJob(context.Context, uuid.UUID, int64) error
	RecordCancellation(context.Context, uuid.UUID, int64, time.Time) error
	CancelDeletedRuns(context.Context, uuid.UUID, int, time.Time) ([]domain.Run, error)
	CancelJob(context.Context, uuid.UUID, domain.Phase, int64) error
}

type Store interface {
	WithinTransaction(context.Context, func(context.Context, Transaction) error) error
}

type Service struct {
	store Store
	now   func() time.Time
}

func NewService(store Store) *Service {
	return &Service{
		store: store,
		now:   time.Now,
	}
}

func (s *Service) Accept(ctx context.Context, receipt domain.InboxReceipt) error {
	if err := receipt.Validate(); err != nil {
		return err
	}
	switch receipt.EventType {
	case domain.EventProcessingRequested:
		return s.request(ctx, receipt)
	case domain.EventItemDeleted:
		return s.deleted(ctx, receipt)
	default:
		return domain.ErrInvalidReceipt
	}
}

func (s *Service) request(ctx context.Context, receipt domain.InboxReceipt) error {
	run, err := domain.NewRun(receipt.RunID, receipt.ItemID, receipt.Generation, receipt.ReceivedAt)
	if err != nil {
		return err
	}
	return s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
		fresh, err := tx.RecordInbox(ctx, receipt)
		if err != nil || !fresh {
			return err
		}
		fresh, err = tx.CreateRun(ctx, run)
		if errors.Is(err, domain.ErrRunCancelled) {
			return nil
		}
		if err != nil || !fresh {
			return err
		}
		jobID, err := tx.InsertExtract(ctx, run.ID())
		if err != nil {
			return err
		}
		return tx.BindExtractJob(ctx, run.ID(), jobID)
	})
}

func (s *Service) deleted(ctx context.Context, receipt domain.InboxReceipt) error {
	const batchSize = 100
	for first := true; ; first = false {
		count := 0
		err := s.store.WithinTransaction(ctx, func(ctx context.Context, tx Transaction) error {
			if first {
				if _, err := tx.RecordInbox(ctx, receipt); err != nil {
					return err
				}
				if err := tx.RecordCancellation(ctx, receipt.ItemID, receipt.DeletedGeneration, receipt.ReceivedAt); err != nil {
					return err
				}
			}
			runs, err := tx.CancelDeletedRuns(ctx, receipt.ItemID, batchSize, s.now().UTC())
			if err != nil {
				return err
			}
			for _, run := range runs {
				for _, ref := range []struct {
					phase domain.Phase
					id    int64
				}{
					{domain.PhaseExtract, run.ExtractJobID()},
					{domain.PhaseDeliver, run.DeliveryJobID()},
				} {
					if ref.id > 0 {
						if err := tx.CancelJob(ctx, run.ID(), ref.phase, ref.id); err != nil {
							return err
						}
					}
				}
			}
			count = len(runs)
			return nil
		})
		if err != nil {
			return err
		}
		if count < batchSize {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
