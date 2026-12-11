package delivery

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

type Repository interface {
	LockClientRegistrations(ctx context.Context, ownerID uuid.UUID) error
	CountActiveClients(ctx context.Context, ownerID uuid.UUID) (int, error)
	LockItem(ctx context.Context, itemID uuid.UUID) error
	RequireLiveItem(ctx context.Context, itemID uuid.UUID) error
	Register(ctx context.Context, ownerID uuid.UUID, client domain.Client) error
	ListClients(ctx context.Context, ownerID uuid.UUID) ([]domain.Client, error)
	RequireClient(ctx context.Context, ownerID, clientID uuid.UUID, forUpdate bool) error
	Revoke(ctx context.Context, ownerID, clientID uuid.UUID, now time.Time) error
	FindReceipt(
		ctx context.Context,
		ownerID uuid.UUID,
		key string,
		fingerprint [32]byte,
		now time.Time,
	) (uuid.UUID, error)
	ClaimReceipt(
		ctx context.Context,
		ownerID uuid.UUID,
		key string,
		fingerprint [32]byte,
		deliveryID uuid.UUID,
		now time.Time,
	) (bool, error)
	Insert(ctx context.Context, ownerID, clientID uuid.UUID, record domain.Delivery) error
	PendingSnapshot(ctx context.Context, ownerID, clientID uuid.UUID) (PendingSnapshot, error)
	Inbox(
		ctx context.Context,
		ownerID, clientID uuid.UUID,
		after *Cursor,
		limit int,
	) ([]domain.Delivery, error)
	LockDelivery(ctx context.Context, ownerID, clientID, deliveryID uuid.UUID) (domain.Delivery, error)
	SetState(ctx context.Context, deliveryID uuid.UUID, state domain.State, now time.Time) error
}

type Content interface {
	CheckItem(ctx context.Context, ownerID, itemID uuid.UUID) error
	GetItems(
		ctx context.Context,
		ownerID uuid.UUID,
		itemIDs []uuid.UUID,
	) (map[uuid.UUID]ItemCard, error)
}

type LifecycleRepository interface {
	LockItem(ctx context.Context, itemID uuid.UUID) error
	CancelItem(ctx context.Context, itemID uuid.UUID, version int64, deletedAt, now time.Time) error
	ListActiveItemIDs(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)
	QuarantineLifecycle(ctx context.Context, partition int32, offset int64, now time.Time) error
}

type ItemStates interface {
	MissingItems(ctx context.Context, itemIDs []uuid.UUID) ([]uuid.UUID, error)
}

type Transactor interface {
	WithinTransaction(ctx context.Context, fn func(context.Context) error) error
}
