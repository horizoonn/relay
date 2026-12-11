package deliveryv1

import (
	"context"
	"errors"
	"uuid"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type handler struct {
	pb.UnimplementedContentDeliveryServiceServer
	reader usecase.DeliveryReader
}

func (h *handler) CheckItem(
	ctx context.Context,
	req *pb.CheckItemRequest,
) (*pb.CheckItemResponse, error) {
	items, err := h.read(ctx, req.GetOwnerId(), []string{req.GetItemId()})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, status.Error(codes.NotFound, "item not found")
	}
	return &pb.CheckItemResponse{}, nil
}

func (h *handler) GetItemsForOwner(
	ctx context.Context,
	req *pb.GetItemsForOwnerRequest,
) (*pb.GetItemsForOwnerResponse, error) {
	items, err := h.read(ctx, req.GetOwnerId(), req.GetItemIds())
	if err != nil {
		return nil, err
	}
	result := &pb.GetItemsForOwnerResponse{
		Items: make([]*pb.ItemCard, 0, len(items)),
	}
	for _, item := range items {
		result.Items = append(result.Items, &pb.ItemCard{
			ItemId:       item.ItemID.String(),
			SourceType:   item.SourceType,
			DisplayTitle: item.DisplayTitle,
		})
	}
	return result, nil
}

func (h *handler) GetItemStates(
	ctx context.Context,
	req *pb.GetItemStatesRequest,
) (*pb.GetItemStatesResponse, error) {
	ids, err := parseItemIDs(req.GetItemIds())
	if err != nil {
		return nil, err
	}
	present, err := h.reader.ListExistingDeliveryItems(ctx, ids)
	if err != nil {
		return nil, mapReadError(err)
	}
	index := make(map[uuid.UUID]bool, len(present))
	for _, id := range present {
		index[id] = true
	}
	items := make([]*pb.ItemState, 0, len(ids))
	for _, id := range ids {
		exists := index[id]
		items = append(items, &pb.ItemState{
			ItemId:  id.String(),
			Present: &exists,
		})
	}
	return &pb.GetItemStatesResponse{Items: items}, nil
}

func (h *handler) read(
	ctx context.Context,
	ownerID string,
	itemIDs []string,
) ([]usecase.DeliveryCard, error) {
	owner, err := uuid.Parse(ownerID)
	if err != nil || owner == uuid.Nil() {
		return nil, status.Error(codes.InvalidArgument, "invalid owner")
	}
	ids, err := parseItemIDs(itemIDs)
	if err != nil {
		return nil, err
	}
	items, err := h.reader.ListDeliveryCards(ctx, owner, ids)
	if err != nil {
		return nil, mapReadError(err)
	}
	return items, nil
}

func parseItemIDs(itemIDs []string) ([]uuid.UUID, error) {
	if len(itemIDs) == 0 || len(itemIDs) > usecase.MaxDeliveryItems {
		return nil, status.Error(codes.InvalidArgument, "invalid item batch")
	}
	ids := make([]uuid.UUID, 0, len(itemIDs))
	seen := make(map[uuid.UUID]bool, len(itemIDs))
	for _, value := range itemIDs {
		id, err := uuid.Parse(value)
		if err != nil || id == uuid.Nil() || seen[id] {
			return nil, status.Error(codes.InvalidArgument, "invalid or repeated item ID")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

func mapReadError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "item storage timed out")
	default:
		return status.Error(codes.Unavailable, "item storage unavailable")
	}
}
