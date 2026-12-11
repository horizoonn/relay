package processing

import (
	"context"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type ItemRepository interface {
	GetForUpdate(ctx context.Context, ownerID, itemID uuid.UUID) (domain.Item, error)
}

type Repository interface {
	GetProcessingIntentForUpdate(
		ctx context.Context,
		itemID uuid.UUID,
	) (domain.ProcessingIntent, error)
	UpdateProcessingIntent(ctx context.Context, intent domain.ProcessingIntent) error
	ClaimProcessingRetry(
		ctx context.Context,
		claim usecase.ProcessingRetryClaim,
	) (domain.ProcessingRetryReceipt, bool, error)
	CompleteProcessingRetry(
		ctx context.Context,
		ownerID uuid.UUID,
		key string,
		receipt domain.ProcessingRetryReceipt,
	) error
	NextItemEventVersion(ctx context.Context, ownerID, itemID uuid.UUID) (int64, error)
	AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error
}
