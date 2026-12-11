package deliveryv1

import (
	"context"
	"uuid"

	wireuuid "github.com/google/uuid"

	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *server) RegisterClient(
	ctx context.Context,
	req *deliveryapi.RegisterClient,
) (deliveryapi.RegisterClientRes, error) {
	client, err := s.service.Register(ctx, owner(ctx), req.Name)
	if err != nil {
		return nil, err
	}
	response := clientResponse(client)
	return &response, nil
}

func (s *server) ListClients(ctx context.Context) (deliveryapi.ListClientsRes, error) {
	clients, err := s.service.ListClients(ctx, owner(ctx))
	if err != nil {
		return nil, err
	}
	response := &deliveryapi.ClientList{Clients: make([]deliveryapi.RegisteredClient, 0, len(clients))}
	for _, client := range clients {
		response.Clients = append(response.Clients, clientResponse(client))
	}
	return response, nil
}

func clientResponse(client domain.Client) deliveryapi.RegisteredClient {
	return deliveryapi.RegisteredClient{
		ClientID:     wireuuid.UUID(client.ID),
		Name:         client.Name,
		RegisteredAt: client.RegisteredAt,
	}
}

func (s *server) RevokeClient(
	ctx context.Context,
	params deliveryapi.RevokeClientParams,
) (deliveryapi.RevokeClientRes, error) {
	target := streamTarget{
		owner:  owner(ctx),
		client: uuid.UUID(params.ClientID),
	}
	if err := s.service.Revoke(ctx, target.owner, target.client); err != nil {
		return nil, err
	}
	s.streams.revoke(target)
	return &deliveryapi.RevokeClientNoContent{}, nil
}
