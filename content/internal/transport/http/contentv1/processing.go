package contentv1

import (
	"context"
	"errors"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func (h *Handler) RetryItemProcessing(
	ctx context.Context,
	params contentapi.RetryItemProcessingParams,
) (contentapi.RetryItemProcessingRes, error) {
	owner, err := PrincipalFromContext(ctx)
	if err != nil {
		return nil, err
	}
	receipt, err := h.processing.Retry(ctx, processing.RetryCommand{
		OwnerID:        owner,
		ItemID:         uuid.UUID(params.ItemID),
		IdempotencyKey: params.IdempotencyKey,
		CorrelationID:  httpmiddleware.RequestID(ctx),
	})
	if err != nil {
		return nil, err
	}
	switch receipt.Outcome {
	case domain.ProcessingRetryStarted:
		return &contentapi.StartedProcessingRetryReceiptHeaders{
			XRequestID: httpmiddleware.RequestID(ctx),
			Response: contentapi.StartedProcessingRetryReceipt{
				ItemID:     contentapi.ItemID(receipt.ItemID),
				RunID:      contentapi.ItemID(receipt.RunID),
				Generation: receipt.Generation,
				Outcome:    contentapi.StartedProcessingRetryReceiptOutcomeStarted,
			},
		}, nil
	case domain.ProcessingRetryCoalesced:
		return &contentapi.CoalescedProcessingRetryReceiptHeaders{
			XRequestID: httpmiddleware.RequestID(ctx),
			Response: contentapi.CoalescedProcessingRetryReceipt{
				ItemID:     contentapi.ItemID(receipt.ItemID),
				RunID:      contentapi.ItemID(receipt.RunID),
				Generation: receipt.Generation,
				Outcome:    contentapi.CoalescedProcessingRetryReceiptOutcomeCoalesced,
			},
		}, nil
	default:
		return nil, errors.New("unexpected processing retry receipt outcome")
	}
}
