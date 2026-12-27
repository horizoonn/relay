package delivery

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

type acknowledgementRepository struct {
	Repository
	record domain.Delivery
}

func (*acknowledgementRepository) RequireClient(context.Context, uuid.UUID, uuid.UUID, bool) error {
	return nil
}

func (r *acknowledgementRepository) LockDelivery(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (domain.Delivery, error) {
	return r.record, nil
}

func (r *acknowledgementRepository) SetState(_ context.Context, _ uuid.UUID, state domain.State, _ time.Time) error {
	r.record.State = state
	return nil
}

type acknowledgementTransaction func(context.Context, func(context.Context) error) error

func (tx acknowledgementTransaction) WithinTransaction(ctx context.Context, work func(context.Context) error) error {
	return tx(ctx, work)
}

func TestAckObservesFirstCommittedTransition(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repo := &acknowledgementRepository{
		record: domain.Delivery{
			State:     domain.Pending,
			CreatedAt: now.Add(-time.Minute),
		},
	}
	commitError := errors.New("commit failed")
	committed := false
	tx := acknowledgementTransaction(func(ctx context.Context, work func(context.Context) error) error {
		before := repo.record
		if err := work(ctx); err != nil {
			return err
		}
		if !committed {
			repo.record = before
			return commitError
		}
		return nil
	})
	service := NewService(repo, nil, tx)
	service.now = func() time.Time { return now }
	var observations []time.Duration
	service.ObserveAcknowledgement(func(elapsed time.Duration) {
		observations = append(observations, elapsed)
	})
	ack := func() error { return service.Ack(t.Context(), uuid.New(), uuid.New(), uuid.New()) }

	if err := ack(); !errors.Is(err, commitError) || len(observations) != 0 {
		t.Fatalf("observed failed commit: %v, %v", err, observations)
	}
	committed = true
	if err := ack(); err != nil {
		t.Fatal(err)
	}
	if err := ack(); err != nil {
		t.Fatal(err)
	}
	if len(observations) != 1 || observations[0] != time.Minute {
		t.Fatalf("expected one committed acknowledgement after one minute, got %v", observations)
	}
}
