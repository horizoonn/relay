package delivery

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

type sendStubRepo struct {
	Repository
	findCalls  int
	findResult func(call int) (uuid.UUID, error)
	claimed    bool
	inserted   int
}

func (r *sendStubRepo) FindReceipt(context.Context, uuid.UUID, string, [32]byte, time.Time) (uuid.UUID, error) {
	r.findCalls++
	if r.findResult != nil {
		return r.findResult(r.findCalls)
	}
	return uuid.Nil(), nil
}

func (*sendStubRepo) RequireClient(context.Context, uuid.UUID, uuid.UUID, bool) error { return nil }
func (*sendStubRepo) LockItem(context.Context, uuid.UUID) error                       { return nil }
func (*sendStubRepo) RequireLiveItem(context.Context, uuid.UUID) error                { return nil }
func (r *sendStubRepo) ClaimReceipt(context.Context, uuid.UUID, string, [32]byte, uuid.UUID, time.Time) (bool, error) {
	return r.claimed, nil
}

func (r *sendStubRepo) Insert(context.Context, uuid.UUID, uuid.UUID, domain.Delivery) error {
	r.inserted++
	return nil
}

type sendStubContent struct{}

func (sendStubContent) CheckItem(context.Context, uuid.UUID, uuid.UUID) error { return nil }
func (sendStubContent) GetItems(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID]ItemCard, error) {
	return map[uuid.UUID]ItemCard{}, nil
}

func TestSendRejectsVanishedReceiptOnReplay(t *testing.T) {
	t.Parallel()
	repo := &sendStubRepo{claimed: false}
	tx := acknowledgementTransaction(func(ctx context.Context, work func(context.Context) error) error {
		return work(ctx)
	})
	svc := NewService(repo, sendStubContent{}, tx)
	id, created, err := svc.Send(t.Context(), uuid.New(), uuid.New(), uuid.New(), "expiring-key")
	if err == nil || created || id != uuid.Nil() {
		t.Fatalf("id=%v created=%v err=%v", id, created, err)
	}
}

func TestSendReportsCreatedOnlyForNewDelivery(t *testing.T) {
	t.Parallel()
	existing := uuid.New()
	repo := &sendStubRepo{
		claimed: false,
		findResult: func(call int) (uuid.UUID, error) {
			if call == 2 {
				return existing, nil
			}
			return uuid.Nil(), nil
		},
	}
	tx := acknowledgementTransaction(func(ctx context.Context, work func(context.Context) error) error {
		return work(ctx)
	})
	svc := NewService(repo, sendStubContent{}, tx)
	id, created, err := svc.Send(t.Context(), uuid.New(), uuid.New(), uuid.New(), "race-key")
	if err != nil || created || id != existing || repo.inserted != 0 {
		t.Fatalf("id=%v created=%v err=%v inserted=%d", id, created, err, repo.inserted)
	}
}
