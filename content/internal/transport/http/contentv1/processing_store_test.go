package contentv1

import (
	"context"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type routeProcessingStore struct{}

func (routeProcessingStore) GetProcessingIntentForUpdate(
	context.Context,
	uuid.UUID,
) (domain.ProcessingIntent, error) {
	return domain.ProcessingIntent{}, usecase.ErrProcessingIntentNotFound
}

func (routeProcessingStore) NextItemEventVersion(
	context.Context,
	uuid.UUID,
	uuid.UUID,
) (int64, error) {
	return 1, nil
}

func (routeProcessingStore) CreateItemTombstone(context.Context, usecase.ItemTombstone) error {
	return nil
}
func (routeProcessingStore) AppendOutbox(context.Context, usecase.OutboxEvent) error { return nil }
func (*captureRouteStore) CreateProcessingIntent(context.Context, domain.ProcessingIntent) error {
	return nil
}

func (*captureRouteStore) NextItemEventVersion(
	context.Context,
	uuid.UUID,
	uuid.UUID,
) (int64, error) {
	return 1, nil
}
func (*captureRouteStore) AppendOutbox(context.Context, usecase.OutboxEvent) error { return nil }

func (routeProcessingStore) UpdateProcessingIntent(context.Context, domain.ProcessingIntent) error {
	return nil
}

func (routeProcessingStore) ClaimProcessingRetry(
	context.Context,
	usecase.ProcessingRetryClaim,
) (domain.ProcessingRetryReceipt, bool, error) {
	return domain.ProcessingRetryReceipt{}, true, nil
}

func (routeProcessingStore) CompleteProcessingRetry(
	context.Context,
	uuid.UUID,
	string,
	domain.ProcessingRetryReceipt,
) error {
	return nil
}
