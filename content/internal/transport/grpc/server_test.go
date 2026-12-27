package grpcserver_test

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	deliverypb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"
	processingpb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	"github.com/horizoonn/relay/content/internal/transport/grpc/deliveryv1"
	"github.com/horizoonn/relay/content/internal/transport/grpc/processingv1"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

type stubProcessing struct{}

func (stubProcessing) Begin(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error) {
	return processing.BeginResult{Status: processing.BeginStarted}, nil
}

func (stubProcessing) Apply(context.Context, processing.ApplyCommand) (processing.ApplyResult, error) {
	return processing.ApplyResult{Decision: domain.ProcessingApplied}, nil
}

func (stubProcessing) States(context.Context, []processing.Target) ([]processing.TargetState, error) {
	return nil, nil
}

type stubDelivery struct {
	owner uuid.UUID
	item  uuid.UUID
}

func (s stubDelivery) ListDeliveryCards(_ context.Context, owner uuid.UUID, ids []uuid.UUID) ([]usecase.DeliveryCard, error) {
	for _, id := range ids {
		if owner == s.owner && id == s.item {
			return []usecase.DeliveryCard{{ItemID: s.item, SourceType: "url"}}, nil
		}
	}
	return nil, nil
}

func (s stubDelivery) ListExistingDeliveryItems(_ context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	for _, id := range ids {
		if id == s.item {
			return []uuid.UUID{id}, nil
		}
	}
	return nil, nil
}

func TestSingleServerIsolatesPerServiceTokens(t *testing.T) {
	t.Parallel()
	processingToken := strings.Repeat("p", 32)
	deliveryToken := strings.Repeat("d", 32)
	reader := stubDelivery{owner: uuid.New(), item: uuid.New()}

	registry := prometheus.NewRegistry()
	server, err := grpcserver.NewServer(grpcserver.Options{
		Metrics: registry,
		Services: []grpcserver.ServicePolicy{
			processingv1.Policy(processingToken),
			deliveryv1.Policy(deliveryToken),
		},
		AllowInsecure:   true,
		RequestTimeout:  time.Second,
		MaxRecvMsgBytes: processingv1.MaxRecvMsgBytes,
		MaxSendMsgBytes: processingv1.MaxSendMsgBytes,
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err = processingv1.Register(server, processingv1.NewHandler(stubProcessing{})); err != nil {
		t.Fatal(err)
	}
	if err = deliveryv1.Register(server, reader); err != nil {
		t.Fatal(err)
	}

	listener := bufconn.Listen(1 << 16)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///content-grpc",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	procClient := processingpb.NewContentProcessingServiceClient(conn)
	delivClient := deliverypb.NewContentDeliveryServiceClient(conn)

	procReq := &processingpb.BeginProcessingRequest{
		Attempt: &processingpb.ProcessingAttempt{
			Target: &processingpb.ProcessingTarget{
				ItemId:     uuid.New().String(),
				RunId:      uuid.New().String(),
				Generation: 1,
			},
			AttemptNo:    1,
			AttemptToken: uuid.New().String(),
			Phase:        processingpb.ProcessingPhase_PROCESSING_PHASE_EXTRACT,
		},
	}
	delivReq := &deliverypb.CheckItemRequest{
		OwnerId: reader.owner.String(),
		ItemId:  reader.item.String(),
	}

	procCtx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+processingToken)
	delivCtx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+deliveryToken)

	if _, err = procClient.BeginProcessing(procCtx, procReq); err != nil {
		t.Fatalf("processing token rejected on processing RPC: %v", err)
	}
	if _, err = delivClient.CheckItem(delivCtx, delivReq); err != nil {
		t.Fatalf("delivery token rejected on delivery RPC: %v", err)
	}

	if _, err = delivClient.CheckItem(procCtx, delivReq); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("processing token accepted on delivery RPC: code=%v err=%v", status.Code(err), err)
	}
	if _, err = procClient.BeginProcessing(delivCtx, procReq); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("delivery token accepted on processing RPC: code=%v err=%v", status.Code(err), err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 1 || families[0].GetName() != "relay_grpc_server_duration_seconds" || len(families[0].Metric) != 4 {
		t.Fatalf("expected one duration histogram per method and status: %v", families)
	}
	for _, m := range families[0].Metric {
		if m.GetHistogram().GetSampleCount() != 1 || len(m.Label) != 2 || m.Label[0].GetName() != "code" || m.Label[1].GetName() != "method" {
			t.Fatalf("unexpected gRPC observation: %v", m)
		}
	}
}

func TestSingleServerRejectsUnconfiguredServicePrefix(t *testing.T) {
	t.Parallel()
	processingToken := strings.Repeat("p", 32)
	reader := stubDelivery{owner: uuid.New(), item: uuid.New()}

	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{processingv1.Policy(processingToken)},
		AllowInsecure:   true,
		RequestTimeout:  time.Second,
		MaxRecvMsgBytes: processingv1.MaxRecvMsgBytes,
		MaxSendMsgBytes: processingv1.MaxSendMsgBytes,
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err = deliveryv1.Register(server, reader); err != nil {
		t.Fatal(err)
	}

	listener := bufconn.Listen(1 << 16)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///content-grpc-unconfigured",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+processingToken)
	_, err = deliverypb.NewContentDeliveryServiceClient(conn).CheckItem(ctx, &deliverypb.CheckItemRequest{
		OwnerId: reader.owner.String(),
		ItemId:  reader.item.String(),
	})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unconfigured prefix code = %v, want Unauthenticated", status.Code(err))
	}
}

func TestNewServerValidation(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("t", 32)
	valid := grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{processingv1.Policy(token)},
		AllowInsecure:   true,
		RequestTimeout:  time.Second,
		MaxRecvMsgBytes: processingv1.MaxRecvMsgBytes,
		MaxSendMsgBytes: processingv1.MaxSendMsgBytes,
	}
	if _, err := grpcserver.NewServer(valid, nil); err == nil {
		t.Fatal("accepted nil logger")
	}
	for _, tc := range []struct {
		name   string
		change func(*grpcserver.Options)
	}{
		{
			name:   "no services",
			change: func(o *grpcserver.Options) { o.Services = nil },
		},
		{
			name: "missing prefix slash",
			change: func(o *grpcserver.Options) {
				o.Services = []grpcserver.ServicePolicy{{Name: "x", Prefix: "relay.", Token: token}}
			},
		},
		{
			name: "overlapping prefixes",
			change: func(o *grpcserver.Options) {
				o.Services = []grpcserver.ServicePolicy{processingv1.Policy(token), processingv1.Policy(token)}
			},
		},
		{
			name:   "invalid token",
			change: func(o *grpcserver.Options) { o.Services = []grpcserver.ServicePolicy{processingv1.Policy("short")} },
		},
		{
			name:   "implicit plaintext",
			change: func(o *grpcserver.Options) { o.AllowInsecure = false },
		},
		{
			name:   "zero timeout",
			change: func(o *grpcserver.Options) { o.RequestTimeout = 0 },
		},
		{
			name:   "non-positive message limit",
			change: func(o *grpcserver.Options) { o.MaxRecvMsgBytes = 0 },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := valid
			tc.change(&opts)
			if _, err := grpcserver.NewServer(opts, zap.NewNop()); err == nil {
				t.Fatal("invalid options accepted")
			}
		})
	}
}
