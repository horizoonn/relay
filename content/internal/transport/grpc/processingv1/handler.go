package processingv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"unicode/utf8"
	"uuid"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

type UseCases interface {
	Begin(ctx context.Context, attempt domain.ProcessingAttempt) (processing.BeginResult, error)
	Apply(ctx context.Context, command processing.ApplyCommand) (processing.ApplyResult, error)
	States(ctx context.Context, targets []processing.Target) ([]processing.TargetState, error)
}

type Handler struct {
	pb.UnimplementedContentProcessingServiceServer
	service UseCases
}

func NewHandler(service UseCases) *Handler {
	return &Handler{service: service}
}

func (h *Handler) BeginProcessing(
	ctx context.Context,
	request *pb.BeginProcessingRequest,
) (*pb.BeginProcessingResponse, error) {
	if err := contract.ValidateBeginRequest(request); err != nil {
		return nil, invalidRequest()
	}
	result, err := h.service.Begin(ctx, fromAttempt(request.GetAttempt()))
	if err != nil {
		return nil, rpcError(err)
	}
	response := &pb.BeginProcessingResponse{CurrentAttemptNo: result.CurrentAttemptNo}
	switch result.Status {
	case processing.BeginStarted:
		response.Status = pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED
	case processing.BeginCompleted:
		response.Status = pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_ALREADY_COMPLETED
		response.Receipt = toReceipt(result.Receipt)
	case processing.BeginStaleRun:
		response.Status = pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STALE_GENERATION
		response.CurrentAttemptNo = 0
	case processing.BeginStaleAttempt:
		response.Status = pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STALE_ATTEMPT
	default:
		return nil, status.Error(codes.Internal, "Invalid Begin result")
	}
	if result.Status == processing.BeginStarted &&
		request.GetAttempt().GetPhase() == pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT &&
		result.Source != nil {
		response.Source = &pb.SourceURL{
			OriginalUrl:   result.Source.OriginalURL,
			NormalizedUrl: result.Source.NormalizedURL,
		}
	}
	return response, nil
}

func (h *Handler) ApplyProcessingResult(
	ctx context.Context,
	request *pb.ApplyProcessingResultRequest,
) (*pb.ApplyProcessingResultResponse, error) {
	if err := contract.ValidateApplyRequest(request); err != nil {
		return nil, invalidRequest()
	}
	command := processing.ApplyCommand{
		CorrelationID: correlationIDFromMetadata(ctx),
		Completion: domain.ProcessingCompletion{
			Attempt:    fromAttempt(request.GetAttempt()),
			ResultID:   uuid.MustParse(request.GetResultId()),
			ResultHash: [sha256.Size]byte(request.GetPayloadHash()),
			Result:     fromResult(request.GetResult()),
		},
	}
	result, err := h.service.Apply(ctx, command)
	if err != nil {
		return nil, rpcError(err)
	}
	response := &pb.ApplyProcessingResultResponse{}
	if result.StaleReason != "" {
		response.Status = pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_STALE
		switch result.StaleReason {
		case processing.StaleRun:
			response.StaleReason = pb.ProcessingStaleReason_PROCESSING_STALE_REASON_RUN
		case processing.StaleAttempt:
			response.StaleReason = pb.ProcessingStaleReason_PROCESSING_STALE_REASON_ATTEMPT
		default:
			return nil, status.Error(codes.Internal, "Invalid stale reason")
		}
		return response, nil
	}
	response.SnapshotDecision = toSnapshotDecision(result.SnapshotDecision)
	switch result.Decision {
	case domain.ProcessingApplied:
		response.Status = pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_APPLIED
	case domain.ProcessingAlreadyApplied:
		response.Status = pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_ALREADY_APPLIED
	default:
		return nil, status.Error(codes.Internal, "Invalid Apply result")
	}
	return response, nil
}

func (h *Handler) GetProcessingStates(
	ctx context.Context,
	request *pb.GetProcessingStatesRequest,
) (*pb.GetProcessingStatesResponse, error) {
	if err := contract.ValidateStatesRequest(request); err != nil {
		return nil, invalidRequest()
	}
	targets := make([]processing.Target, 0, len(request.GetTargets()))
	for _, target := range request.GetTargets() {
		targets = append(targets, fromTarget(target))
	}
	states, err := h.service.States(ctx, targets)
	if err != nil {
		return nil, rpcError(err)
	}
	response := &pb.GetProcessingStatesResponse{
		States: make([]*pb.ProcessingTargetState, 0, len(states)),
	}
	for _, state := range states {
		entry := &pb.ProcessingTargetState{
			Target: &pb.ProcessingTarget{
				ItemId:     state.Target.ItemID.String(),
				RunId:      state.Target.RunID.String(),
				Generation: state.Target.Generation,
			},
		}
		switch state.Status {
		case processing.TargetCurrent:
			entry.Status = pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_CURRENT
			entry.State = toState(state.State)
			entry.CurrentAttemptNo = state.CurrentAttemptNo
			entry.Receipt = toReceipt(state.Receipt)
		case processing.TargetObsolete:
			entry.Status = pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_OBSOLETE
		case processing.TargetNotFound:
			entry.Status = pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_NOT_FOUND
		default:
			return nil, status.Error(codes.Internal, "Invalid target state")
		}
		response.States = append(response.States, entry)
	}
	return response, nil
}

func invalidRequest() error {
	return status.Error(codes.InvalidArgument, "Invalid processing request")
}

func correlationIDFromMetadata(ctx context.Context) string {
	for _, key := range []string{"x-correlation-id", "x-request-id"} {
		values := metadata.ValueFromIncomingContext(ctx, key)
		if len(values) != 1 {
			continue
		}
		value := strings.TrimSpace(values[0])
		if value != "" && len(value) <= 128 && utf8.ValidString(value) && !strings.ContainsAny(value, "\r\n\x00") {
			return value
		}
	}
	return ""
}

func rpcError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "Request cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "Request deadline exceeded")
	case errors.Is(err, itemusecase.ErrItemNotFound):
		return status.Error(codes.NotFound, "Item not found")
	case errors.Is(err, processing.ErrInvalidRequest),
		errors.Is(err, domain.ErrInvalidProcessingResult):
		return invalidRequest()
	case errors.Is(err, domain.ErrProcessingResultConflict):
		return status.Error(codes.FailedPrecondition, "Conflicting terminal result")
	default:
		return status.Error(codes.Internal, "Processing request failed")
	}
}
