package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

type lifecycleRPC struct {
	pb.UnimplementedContentProcessingServiceServer
	entered chan struct{}
	once    sync.Once
	block   bool
}

func (s *lifecycleRPC) BeginProcessing(
	ctx context.Context,
	_ *pb.BeginProcessingRequest,
) (*pb.BeginProcessingResponse, error) {
	s.once.Do(func() { close(s.entered) })
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &pb.BeginProcessingResponse{Status: pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED}, nil
}

func TestBothListenersShutdownWithoutDatabase(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		t.Run(map[bool]string{false: "graceful", true: "deadline"}[blocked], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service := &lifecycleRPC{
				entered: make(chan struct{}),
				block:   blocked,
			}
			grpcServer := grpc.NewServer()
			pb.RegisterContentProcessingServiceServer(grpcServer, service)
			application := &App{
				log:               zap.NewNop(),
				processingServer:  grpcServer,
				processingAddress: "127.0.0.1:0",
				server: &http.Server{
					Addr:              "127.0.0.1:0",
					ReadHeaderTimeout: time.Second,
					Handler: http.HandlerFunc(func(
						w http.ResponseWriter,
						_ *http.Request,
					) {
						w.WriteHeader(http.StatusNoContent)
					}),
				},
				shutdownTimeout: 100 * time.Millisecond,
			}
			t.Cleanup(func() { cancel(); grpcServer.Stop(); _ = application.server.Close() })
			done := make(chan error, 1)
			go func() { done <- application.serve(ctx) }()
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for !application.acceptingRequests.Load() {
				select {
				case err := <-done:
					t.Fatal("servers stopped during startup", err)
				case <-deadline.C:
					t.Fatal("servers did not become ready")
				case <-ticker.C:
				}
			}
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+application.HTTPAddress(), nil)
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Timeout: time.Second}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			if closeErr := response.Body.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if response.StatusCode != http.StatusNoContent {
				t.Fatal(response.StatusCode)
			}
			conn, err := grpc.NewClient(
				"passthrough:///"+application.ProcessingAddress(),
				grpc.WithTransportCredentials(insecure.NewCredentials()),
			)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			callDone := make(chan error, 1)
			go func() {
				_, err := pb.NewContentProcessingServiceClient(conn).BeginProcessing(t.Context(), &pb.BeginProcessingRequest{})
				callDone <- err
			}()
			select {
			case <-service.entered:
			case <-deadline.C:
				t.Fatal("RPC did not enter")
			}
			if !blocked {
				if err := <-callDone; err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			select {
			case err := <-done:
				if blocked && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("forced shutdown lost deadline", err)
				}
				if !blocked && err != nil {
					t.Fatal(err)
				}
			case <-deadline.C:
				t.Fatal("bounded shutdown stalled")
			}
			if application.acceptingRequests.Load() {
				t.Fatal("readiness remained true after shutdown")
			}
			if blocked {
				select {
				case <-callDone:
				case <-deadline.C:
					t.Fatal("forced Stop did not cancel RPC")
				}
			}
		})
	}
}
