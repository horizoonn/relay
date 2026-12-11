package contentgrpc

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"google.golang.org/grpc"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/usecase/reconciliation"
)

func (s *rpcServer) GetProcessingStates(
	_ context.Context,
	request *pb.GetProcessingStatesRequest,
) (*pb.GetProcessingStatesResponse, error) {
	return s.states(request)
}

func TestStatesRejectsMalformedResponsesAndKeepsTerminalIdentity(t *testing.T) {
	token := uuid.New().String()
	var response atomic.Pointer[pb.GetProcessingStatesResponse]
	server := &rpcServer{states: func(*pb.GetProcessingStatesRequest) (*pb.GetProcessingStatesResponse, error) {
		return response.Load(), nil
	}}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcServer := grpc.NewServer()
	pb.RegisterContentProcessingServiceServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(func() { grpcServer.Stop(); _ = listener.Close() })
	client, err := New(Config{
		Address:       listener.Addr().String(),
		Token:         token,
		AllowInsecure: true,
		Timeout:       time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	target := domain.Target{
		ItemID:     uuid.New(),
		RunID:      uuid.New(),
		Generation: 1,
	}
	wire := &pb.ProcessingTarget{
		ItemId:     target.ItemID.String(),
		RunId:      target.RunID.String(),
		Generation: 1,
	}
	id := uuid.New()
	for _, scenario := range []struct {
		name  string
		state *pb.ProcessingTargetState
		valid bool
	}{
		{
			name:  "pending",
			valid: true,
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_CURRENT,
				State:  pb.ProcessingState_PROCESSING_STATE_PENDING,
			},
		},
		{
			name:  "missing",
			valid: true,
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_NOT_FOUND,
			},
		},
		{
			name:  "receipt",
			valid: true,
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_CURRENT,
				State:  pb.ProcessingState_PROCESSING_STATE_READY,
				Receipt: &pb.ProcessingResultReceipt{
					ResultId:    id.String(),
					PayloadHash: make([]byte, 32),
					Outcome:     pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
				},
			},
		},
		{
			name: "wrong target",
			state: &pb.ProcessingTargetState{
				Target: &pb.ProcessingTarget{
					ItemId:     uuid.New().String(),
					RunId:      target.RunID.String(),
					Generation: 1,
				},
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_NOT_FOUND,
			},
		},
		{
			name: "unknown status",
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus(99),
			},
		},
		{
			name: "missing terminal receipt",
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_CURRENT,
				State:  pb.ProcessingState_PROCESSING_STATE_FAILED,
			},
		},
		{
			name: "receipt on obsolete",
			state: &pb.ProcessingTargetState{
				Target: wire,
				Status: pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_OBSOLETE,
				Receipt: &pb.ProcessingResultReceipt{
					ResultId:    id.String(),
					PayloadHash: make([]byte, 32),
					Outcome:     pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
				},
			},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			response.Store(&pb.GetProcessingStatesResponse{States: []*pb.ProcessingTargetState{scenario.state}})
			states, callErr := client.States(t.Context(), []domain.Target{target})
			if !scenario.valid {
				if !errors.Is(callErr, reconciliation.ErrInvalidStates) {
					t.Fatal("malformed observation accepted", callErr)
				}
				return
			}
			if callErr != nil || len(states) != 1 || states[0].Target != target {
				t.Fatal(states, callErr)
			}
			if scenario.name == "receipt" && (states[0].Receipt == nil || states[0].Receipt.ID != id) {
				t.Fatal("terminal identity changed")
			}
		})
	}
	response.Store(&pb.GetProcessingStatesResponse{})
	if _, err = client.States(t.Context(), []domain.Target{target}); !errors.Is(err, reconciliation.ErrInvalidStates) {
		t.Fatal("truncated batch accepted", err)
	}
}
