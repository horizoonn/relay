package deliveryv1

import (
	"context"
	"uuid"

	wireuuid "github.com/google/uuid"

	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"
)

func (s *server) SendDelivery(
	ctx context.Context,
	req *deliveryapi.Send,
	params deliveryapi.SendDeliveryParams,
) (deliveryapi.SendDeliveryRes, error) {
	target := streamTarget{
		owner:  owner(ctx),
		client: uuid.UUID(req.TargetClientID),
	}
	id, created, err := s.service.Send(ctx, target.owner, target.client, uuid.UUID(req.ItemID), params.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if created {
		s.streams.notify(target, id)
	}
	return &deliveryapi.Receipt{DeliveryID: wireuuid.UUID(id)}, nil
}
