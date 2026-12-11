package contentgrpc

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

const (
	maxRecvMsgBytes = 128 << 10
	requestTimeout  = time.Second
)

type Client struct {
	conn  *grpc.ClientConn
	rpc   pb.ContentDeliveryServiceClient
	token string
}

func New(address, token string, transport credentials.TransportCredentials) (*Client, error) {
	conn, err := grpc.NewClient(
		address,
		grpc.WithTransportCredentials(transport),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgBytes)),
	)
	if err != nil {
		return nil, fmt.Errorf("create Content client: %w", err)
	}
	return &Client{
		conn:  conn,
		rpc:   pb.NewContentDeliveryServiceClient(conn),
		token: token,
	}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) CheckItem(ctx context.Context, owner, item uuid.UUID) error {
	ctx, cancel := c.request(ctx)
	defer cancel()
	_, err := c.rpc.CheckItem(ctx, &pb.CheckItemRequest{
		OwnerId: owner.String(),
		ItemId:  item.String(),
	})
	if err == nil {
		return nil
	}
	if status.Code(err) == codes.NotFound {
		return domain.ErrNotFound
	}
	return fmt.Errorf("%w: check item (%s): %w", domain.ErrContentUnavailable, status.Code(err), err)
}

func (c *Client) GetItems(
	ctx context.Context,
	owner uuid.UUID,
	ids []uuid.UUID,
) (map[uuid.UUID]delivery.ItemCard, error) {
	ctx, cancel := c.request(ctx)
	defer cancel()
	arguments := make([]string, 0, len(ids))
	requested := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		arguments = append(arguments, id.String())
		requested[id] = true
	}
	response, err := c.rpc.GetItemsForOwner(ctx, &pb.GetItemsForOwnerRequest{
		OwnerId: owner.String(),
		ItemIds: arguments,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: get items (%s): %w", domain.ErrContentUnavailable, status.Code(err), err)
	}
	items := make(map[uuid.UUID]delivery.ItemCard, len(response.GetItems()))
	for _, item := range response.GetItems() {
		id, err := uuid.Parse(item.GetItemId())
		kind := item.GetSourceType()
		_, duplicate := items[id]
		if err != nil || !requested[id] || duplicate || (kind != "url" && kind != "text") {
			return nil, domain.ErrContentUnavailable
		}
		items[id] = delivery.ItemCard{
			Type:         kind,
			DisplayTitle: item.DisplayTitle,
		}
	}
	return items, nil
}

func (c *Client) MissingItems(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	ctx, cancel := c.request(ctx)
	defer cancel()
	arguments := make([]string, 0, len(ids))
	for _, id := range ids {
		arguments = append(arguments, id.String())
	}
	response, err := c.rpc.GetItemStates(ctx, &pb.GetItemStatesRequest{ItemIds: arguments})
	if err != nil {
		return nil, fmt.Errorf("%w: get item states (%s): %w", domain.ErrContentUnavailable, status.Code(err), err)
	}
	if len(response.GetItems()) != len(ids) {
		return nil, fmt.Errorf("%w: item state count mismatch", domain.ErrContentUnavailable)
	}
	var missing []uuid.UUID
	for i, item := range response.GetItems() {
		if item.GetItemId() != arguments[i] || item.Present == nil {
			return nil, domain.ErrContentUnavailable
		}
		if !item.GetPresent() {
			missing = append(missing, ids[i])
		}
	}
	return missing, nil
}

func (c *Client) request(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
	return context.WithTimeout(ctx, requestTimeout)
}
