package deliveryv1

import (
	"context"
	"uuid"

	wireuuid "github.com/google/uuid"

	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

func (s *server) ListInbox(
	ctx context.Context,
	params deliveryapi.ListInboxParams,
) (deliveryapi.ListInboxRes, error) {
	ownerID, clientID := owner(ctx), uuid.UUID(params.ClientID)
	var after *delivery.Cursor
	if encoded, set := params.Cursor.Get(); set {
		cursor, err := s.cursors.decode(encoded, ownerID, clientID)
		if err != nil {
			return nil, err
		}
		after = &cursor
	}
	entries, next, err := s.service.Inbox(ctx, ownerID, clientID, after, params.Limit.Or(20))
	if err != nil {
		return nil, err
	}
	response := &deliveryapi.Inbox{Deliveries: make([]deliveryapi.InboxEntry, 0, len(entries))}
	for _, entry := range entries {
		row := entry.Delivery
		card := deliveryapi.InboxEntry{
			DeliveryID: wireuuid.UUID(row.ID),
			ItemID:     wireuuid.UUID(row.ItemID),
			SourceType: deliveryapi.InboxEntrySourceType(entry.Item.Type),
			State:      deliveryapi.InboxEntryState(row.State),
			CreatedAt:  row.CreatedAt,
		}
		if entry.Item.DisplayTitle != nil {
			card.DisplayTitle.SetTo(*entry.Item.DisplayTitle)
		}
		response.Deliveries = append(response.Deliveries, card)
	}
	if next != nil {
		token, err := s.cursors.encode(ownerID, clientID, *next)
		if err != nil {
			return nil, err
		}
		response.NextCursor.SetTo(token)
	}
	return response, nil
}

func (s *server) AckDelivery(
	ctx context.Context,
	params deliveryapi.AckDeliveryParams,
) (deliveryapi.AckDeliveryRes, error) {
	if err := s.service.Ack(ctx, owner(ctx), uuid.UUID(params.ClientID), uuid.UUID(params.DeliveryID)); err != nil {
		return nil, err
	}
	return &deliveryapi.AckDeliveryNoContent{}, nil
}

func (s *server) DismissDelivery(
	ctx context.Context,
	params deliveryapi.DismissDeliveryParams,
) (deliveryapi.DismissDeliveryRes, error) {
	if err := s.service.Dismiss(ctx, owner(ctx), uuid.UUID(params.ClientID), uuid.UUID(params.DeliveryID)); err != nil {
		return nil, err
	}
	return &deliveryapi.DismissDeliveryNoContent{}, nil
}
