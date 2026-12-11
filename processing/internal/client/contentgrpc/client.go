package contentgrpc

import (
	"context"
	"crypto/tls"
	"errors"
	"time"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/horizoonn/relay/platform/pkg/configval"
	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/resultproto"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

const (
	maxMessageBytes     = 1 << 20
	maxClientTimeout    = 5 * time.Second
	maxOriginalURLBytes = 8192
)

type Config struct {
	Address       string
	Token         string
	AllowInsecure bool
	TLS           *tls.Config
	Timeout       time.Duration
}
type Client struct {
	connection *grpc.ClientConn
	rpc        pb.ContentProcessingServiceClient
	token      string
	timeout    time.Duration
}

func New(cfg Config) (*Client, error) {
	if cfg.Address == "" || configval.ServiceToken(cfg.Token) != nil ||
		cfg.Timeout <= 0 || cfg.Timeout > maxClientTimeout ||
		(!cfg.AllowInsecure && (cfg.TLS == nil || cfg.TLS.InsecureSkipVerify)) {
		return nil, workflow.ErrContentConfiguration
	}
	if cfg.AllowInsecure && cfg.TLS != nil {
		return nil, workflow.ErrContentConfiguration
	}
	var transport credentials.TransportCredentials
	if cfg.AllowInsecure {
		transport = insecure.NewCredentials()
	} else {
		settings := cfg.TLS.Clone()
		settings.MinVersion = max(settings.MinVersion, tls.VersionTLS13)
		transport = credentials.NewTLS(settings)
	}
	conn, err := grpc.NewClient(
		cfg.Address,
		grpc.WithTransportCredentials(transport),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMessageBytes),
			grpc.MaxCallSendMsgSize(maxMessageBytes),
		),
	)
	if err != nil {
		return nil, workflow.ErrContentConfiguration
	}
	return &Client{
		connection: conn,
		rpc:        pb.NewContentProcessingServiceClient(conn),
		token:      cfg.Token,
		timeout:    cfg.Timeout,
	}, nil
}
func (c *Client) Close() error { return c.connection.Close() }
func (c *Client) Begin(
	ctx context.Context,
	target domain.Target,
	attempt domain.Attempt,
) (workflow.BeginResult, error) {
	request := &pb.BeginProcessingRequest{Attempt: toAttempt(target, attempt)}
	if err := contract.ValidateBeginRequest(request); err != nil {
		return workflow.BeginResult{}, workflow.ErrInvalidResponse
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
	response, err := c.rpc.BeginProcessing(ctx, request)
	if err != nil {
		return workflow.BeginResult{}, safeError(err)
	}
	if response.GetCurrentAttemptNo() < 0 {
		return workflow.BeginResult{}, workflow.ErrInvalidResponse
	}
	result := workflow.BeginResult{CurrentAttempt: response.GetCurrentAttemptNo()}
	switch response.GetStatus() {
	case pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_UNSPECIFIED:
		return workflow.BeginResult{}, workflow.ErrInvalidResponse
	case pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED:
		result.Status = workflow.BeginStarted
		if attempt.Phase == domain.PhaseExtract {
			result.OriginalURL = response.GetSource().GetOriginalUrl()
			if result.OriginalURL == "" || len(result.OriginalURL) > maxOriginalURLBytes {
				return workflow.BeginResult{}, workflow.ErrInvalidResponse
			}
		} else if response.GetSource() != nil {
			return workflow.BeginResult{}, workflow.ErrInvalidResponse
		}
	case pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_ALREADY_COMPLETED:
		result.Status = workflow.BeginCompleted
		receipt, receiptErr := fromReceipt(response.GetReceipt())
		if receiptErr != nil {
			return workflow.BeginResult{}, receiptErr
		}
		result.Receipt = receipt
	case pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STALE_GENERATION:
		result.Status = workflow.BeginObsolete
	case pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STALE_ATTEMPT:
		if result.CurrentAttempt < attempt.Number {
			return workflow.BeginResult{}, workflow.ErrInvalidResponse
		}
		result.Status = workflow.BeginStaleAttempt
	default:
		return workflow.BeginResult{}, workflow.ErrInvalidResponse
	}
	return result, nil
}

func (c *Client) Apply(
	ctx context.Context,
	target domain.Target,
	attempt domain.Attempt,
	result domain.StoredResult,
) (workflow.ApplyStatus, error) {
	wire := resultproto.ToProto(result.Result)
	request := &pb.ApplyProcessingResultRequest{
		Attempt:     toAttempt(target, attempt),
		ResultId:    result.ID.String(),
		PayloadHash: result.Hash[:],
		Result:      wire,
	}
	if err := contract.ValidateApplyRequest(request); err != nil {
		return "", workflow.ErrResultRejected
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
	response, err := c.rpc.ApplyProcessingResult(ctx, request)
	if err != nil {
		return "", safeError(err)
	}
	switch response.GetStatus() {
	case pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_UNSPECIFIED:
		return "", workflow.ErrInvalidResponse
	case pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_APPLIED, pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_ALREADY_APPLIED:
		return workflow.ApplyAccepted, nil
	case pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_STALE:
		switch response.GetStaleReason() {
		case pb.ProcessingStaleReason_PROCESSING_STALE_REASON_UNSPECIFIED:
			return "", workflow.ErrInvalidResponse
		case pb.ProcessingStaleReason_PROCESSING_STALE_REASON_RUN:
			return workflow.ApplyObsolete, nil
		case pb.ProcessingStaleReason_PROCESSING_STALE_REASON_ATTEMPT:
			return workflow.ApplyStaleAttempt, nil
		}
	}
	return "", workflow.ErrInvalidResponse
}

func toAttempt(target domain.Target, a domain.Attempt) *pb.ProcessingAttempt {
	phase := pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT
	if a.Phase == domain.PhaseDeliver {
		phase = pb.ProcessingPhase_PROCESSING_PHASE_DELIVER
	}
	return &pb.ProcessingAttempt{
		Target: &pb.ProcessingTarget{
			ItemId:     target.ItemID.String(),
			RunId:      target.RunID.String(),
			Generation: target.Generation,
		},
		AttemptNo:    a.Number,
		AttemptToken: a.Token.String(),
		Phase:        phase,
	}
}

func safeError(err error) error {
	code := status.Code(err)
	if code == codes.NotFound {
		return workflow.ErrTargetNotFound
	}
	if code == codes.Unauthenticated || code == codes.PermissionDenied {
		return workflow.ErrContentConfiguration
	}
	if code == codes.InvalidArgument || code == codes.FailedPrecondition {
		return workflow.ErrResultRejected
	}
	if code == codes.Canceled || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return workflow.ErrContentUnavailable
}

func fromReceipt(receipt *pb.ProcessingResultReceipt) (domain.Receipt, error) {
	id, err := uuid.Parse(receipt.GetResultId())
	validOutcome := receipt.GetOutcome() == pb.ProcessingOutcome_PROCESSING_OUTCOME_READY ||
		receipt.GetOutcome() == pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED
	if err != nil || id == uuid.Nil() || len(receipt.GetPayloadHash()) != 32 || !validOutcome {
		return domain.Receipt{}, workflow.ErrInvalidResponse
	}
	result := domain.Receipt{
		ID:      id,
		Outcome: domain.OutcomeReady,
	}
	copy(result.Hash[:], receipt.GetPayloadHash())
	if receipt.GetOutcome() == pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED {
		result.Outcome = domain.OutcomeFailed
	}
	return result, nil
}
