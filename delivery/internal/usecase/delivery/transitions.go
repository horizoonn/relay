package delivery

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *Service) Ack(ctx context.Context, ownerID, clientID, deliveryID uuid.UUID) error {
	elapsed, changed, err := s.transition(ctx, ownerID, clientID, deliveryID, domain.Delivery.Acknowledge)
	if err == nil && changed && s.onAcknowledgement != nil {
		s.onAcknowledgement(elapsed)
	}
	return err
}

func (s *Service) Dismiss(ctx context.Context, ownerID, clientID, deliveryID uuid.UUID) error {
	_, _, err := s.transition(ctx, ownerID, clientID, deliveryID, domain.Delivery.Dismiss)
	return err
}

func (s *Service) transition(
	ctx context.Context,
	ownerID, clientID, deliveryID uuid.UUID,
	apply func(domain.Delivery) (domain.State, error),
) (time.Duration, bool, error) {
	var elapsed time.Duration
	changed := false
	err := s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		changed = false
		if err := s.repo.RequireClient(ctx, ownerID, clientID, true); err != nil {
			return err
		}
		record, err := s.repo.LockDelivery(ctx, ownerID, clientID, deliveryID)
		if err != nil {
			return err
		}
		next, err := apply(record)
		if err != nil || next == record.State {
			return err
		}
		now := s.now().UTC()
		if err := s.repo.SetState(ctx, deliveryID, next, now); err != nil {
			return err
		}
		elapsed = now.Sub(record.CreatedAt)
		changed = true
		return nil
	})
	return elapsed, changed, err
}
