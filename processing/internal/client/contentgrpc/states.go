package contentgrpc

import (
	"context"

	"google.golang.org/grpc/metadata"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/usecase/reconciliation"
)

func (c *Client) States(
	ctx context.Context,
	targets []domain.Target,
) ([]reconciliation.State, error) {
	request := &pb.GetProcessingStatesRequest{Targets: make([]*pb.ProcessingTarget, len(targets))}
	for i, t := range targets {
		request.Targets[i] = &pb.ProcessingTarget{
			ItemId:     t.ItemID.String(),
			RunId:      t.RunID.String(),
			Generation: t.Generation,
		}
	}
	if contract.ValidateStatesRequest(request) != nil {
		return nil, reconciliation.ErrInvalidStates
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
	response, err := c.rpc.GetProcessingStates(ctx, request)
	if err != nil {
		return nil, safeError(err)
	}
	wireStates := response.GetStates()
	if len(wireStates) != len(targets) {
		return nil, reconciliation.ErrInvalidStates
	}
	states := make([]reconciliation.State, len(targets))
	for i, target := range targets {
		state := wireStates[i]
		if state.GetTarget().GetItemId() != target.ItemID.String() ||
			state.GetTarget().GetRunId() != target.RunID.String() ||
			state.GetTarget().GetGeneration() != target.Generation ||
			state.GetCurrentAttemptNo() < 0 {
			return nil, reconciliation.ErrInvalidStates
		}
		out, stateErr := fromTargetState(state, target)
		if stateErr != nil {
			return nil, stateErr
		}
		states[i] = out
	}
	return states, nil
}

func fromTargetState(
	state *pb.ProcessingTargetState,
	target domain.Target,
) (reconciliation.State, error) {
	out := reconciliation.State{Target: target}
	switch state.GetStatus() {
	case pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_UNSPECIFIED:
		return out, reconciliation.ErrInvalidStates
	case pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_CURRENT:
		out.Status = reconciliation.Current
		receipt, err := currentStateReceipt(state)
		if err != nil {
			return out, err
		}
		out.Receipt = receipt
	case pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_OBSOLETE:
		out.Status = reconciliation.Obsolete
	case pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_NOT_FOUND:
		out.Status = reconciliation.NotFound
	default:
		return out, reconciliation.ErrInvalidStates
	}
	if out.Status != reconciliation.Current &&
		(state.GetReceipt() != nil ||
			state.GetState() != pb.ProcessingState_PROCESSING_STATE_UNSPECIFIED ||
			state.GetCurrentAttemptNo() != 0) {
		return out, reconciliation.ErrInvalidStates
	}
	return out, nil
}

func currentStateReceipt(state *pb.ProcessingTargetState) (*domain.Receipt, error) {
	switch state.GetState() {
	case pb.ProcessingState_PROCESSING_STATE_UNSPECIFIED:
		return nil, reconciliation.ErrInvalidStates
	case pb.ProcessingState_PROCESSING_STATE_PENDING, pb.ProcessingState_PROCESSING_STATE_PROCESSING:
		if state.GetReceipt() != nil {
			return nil, reconciliation.ErrInvalidStates
		}
		return nil, nil //nolint:nilnil // Active targets have no terminal receipt.
	case pb.ProcessingState_PROCESSING_STATE_READY, pb.ProcessingState_PROCESSING_STATE_FAILED:
		receipt, err := fromReceipt(state.GetReceipt())
		if err != nil {
			return nil, reconciliation.ErrInvalidStates
		}
		expected := pb.ProcessingOutcome_PROCESSING_OUTCOME_READY
		if state.State == pb.ProcessingState_PROCESSING_STATE_FAILED {
			expected = pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED
		}
		if state.GetReceipt().GetOutcome() != expected {
			return nil, reconciliation.ErrInvalidStates
		}
		return &receipt, nil
	default:
		return nil, reconciliation.ErrInvalidStates
	}
}
