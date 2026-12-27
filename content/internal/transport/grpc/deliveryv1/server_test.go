package deliveryv1

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type ownerReader struct{ owner, item uuid.UUID }

func (r ownerReader) ListDeliveryCards(
	_ context.Context,
	owner uuid.UUID,
	ids []uuid.UUID,
) ([]usecase.DeliveryCard, error) {
	for _, id := range ids {
		if owner == r.owner && id == r.item {
			return []usecase.DeliveryCard{{
				ItemID:     r.item,
				SourceType: "url",
			}}, nil
		}
	}
	return nil, nil
}

func (r ownerReader) ListExistingDeliveryItems(
	_ context.Context,
	ids []uuid.UUID,
) ([]uuid.UUID, error) {
	for _, id := range ids {
		if id == r.item {
			return []uuid.UUID{id}, nil
		}
	}
	return nil, nil
}

func newTestServer(reader usecase.DeliveryReader, token string, allowInsecure bool) (*grpc.Server, error) {
	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{Policy(token)},
		AllowInsecure:   allowInsecure,
		RequestTimeout:  time.Second,
		MaxRecvMsgBytes: MaxRecvMsgBytes,
		MaxSendMsgBytes: MaxSendMsgBytes,
	}, zap.NewNop())
	if err != nil {
		return nil, err
	}
	if err := Register(server, reader); err != nil {
		return nil, err
	}
	return server, nil
}

func TestDeliveryRPCAuthenticationScopeAndBatch(t *testing.T) {
	t.Parallel()
	reader := ownerReader{
		owner: uuid.New(),
		item:  uuid.New(),
	}
	token := strings.Repeat("a", 32)
	listener := bufconn.Listen(1 << 16)
	server, serverErr := newTestServer(reader, token, true)
	if serverErr != nil {
		t.Fatal(serverErr)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	connection, dialErr := grpc.NewClient("passthrough:///delivery", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if dialErr != nil {
		t.Fatal(dialErr)
	}
	t.Cleanup(func() { _ = connection.Close() })
	client := pb.NewContentDeliveryServiceClient(connection)
	req := &pb.CheckItemRequest{
		OwnerId: reader.owner.String(),
		ItemId:  reader.item.String(),
	}
	if _, err := client.CheckItem(t.Context(), req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("missing service credential: %v", err)
	}
	if _, err := client.CheckItem(
		metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer wrong"),
		req,
	); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("wrong service credential: %v", err)
	}
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
	if _, err := client.CheckItem(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CheckItem(ctx, &pb.CheckItemRequest{
		OwnerId: uuid.New().String(),
		ItemId:  req.ItemId,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("foreign item: %v", err)
	}
	response, err := client.GetItemsForOwner(ctx, &pb.GetItemsForOwnerRequest{
		OwnerId: req.OwnerId,
		ItemIds: []string{req.ItemId, uuid.New().String()},
	})
	if err != nil || len(response.GetItems()) != 1 || response.GetItems()[0].GetItemId() != req.ItemId {
		t.Fatalf("unexpected batch result: %v, %v", response, err)
	}
	absent := uuid.New().String()
	states, stateErr := client.GetItemStates(ctx, &pb.GetItemStatesRequest{ItemIds: []string{absent, req.ItemId}})
	if stateErr != nil || len(states.GetItems()) != 2 {
		t.Fatalf("unexpected state response: %v, %v", states, stateErr)
	}
	got := states.GetItems()
	if got[0].GetItemId() != absent || got[0].Present == nil || got[0].GetPresent() ||
		got[1].GetItemId() != req.ItemId || !got[1].GetPresent() {
		t.Fatalf("missing explicit ordered item states: %v", states)
	}
	ids := make([]string, usecase.MaxDeliveryItems+1)
	for i := range ids {
		ids[i] = uuid.New().String()
	}
	if _, err := client.GetItemsForOwner(ctx, &pb.GetItemsForOwnerRequest{
		OwnerId: req.OwnerId,
		ItemIds: ids,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("oversized batch: %v", err)
	}
}

type panicReader struct{}

func (panicReader) ListDeliveryCards(
	context.Context,
	uuid.UUID,
	[]uuid.UUID,
) ([]usecase.DeliveryCard, error) {
	panic("boom")
}

func (panicReader) ListExistingDeliveryItems(context.Context, []uuid.UUID) ([]uuid.UUID, error) {
	return nil, context.DeadlineExceeded
}

func TestDeliveryRPCValidationPanicRecoveryAndDeadline(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("b", 32)
	if _, err := newTestServer(nil, token, true); err == nil {
		t.Fatal("expected error for nil reader")
	}
	if _, err := newTestServer(panicReader{}, "", true); err == nil {
		t.Fatal("expected error for empty token")
	}
	if _, err := newTestServer(panicReader{}, token, false); err == nil {
		t.Fatal("expected error when TLS is missing and AllowInsecure is false")
	}

	listener := bufconn.Listen(1 << 16)
	server, err := newTestServer(panicReader{}, token, true)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	connection, err := grpc.NewClient("passthrough:///delivery-panic", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })

	client := pb.NewContentDeliveryServiceClient(connection)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)

	if _, err := client.CheckItem(ctx, &pb.CheckItemRequest{
		OwnerId: uuid.New().String(),
		ItemId:  uuid.New().String(),
	}); status.Code(err) != codes.Internal {
		t.Fatalf("panic RPC code = %v, want Internal", status.Code(err))
	}
	if _, err := client.GetItemStates(ctx, &pb.GetItemStatesRequest{
		ItemIds: []string{uuid.New().String()},
	}); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("deadline RPC code = %v, want DeadlineExceeded", status.Code(err))
	}
}
