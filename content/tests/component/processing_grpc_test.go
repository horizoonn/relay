//go:build component

package component

import (
	"encoding/json/v2"
	"net"
	"net/http"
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

	"github.com/horizoonn/relay/platform/pkg/postgres"
	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	processinggrpc "github.com/horizoonn/relay/content/internal/transport/grpc/processingv1"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func TestCaptureBeginApplyReadRetryDeleteThroughGRPC(t *testing.T) {
	f := newFixture(t)
	tx := postgres.NewTxManager(f.pool)
	repo := newTestRepository(tx.Executor)
	token := uuid.New().String()
	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{processinggrpc.Policy(token)},
		AllowInsecure:   true,
		RequestTimeout:  5 * time.Second,
		MaxRecvMsgBytes: processinggrpc.MaxRecvMsgBytes,
		MaxSendMsgBytes: processinggrpc.MaxSendMsgBytes,
	}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err = processinggrpc.Register(server, processinggrpc.NewHandler(processing.NewInternalService(repo, repo, tx))); err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(f.ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		if serveErr := <-serveDone; serveErr != nil {
			t.Error(serveErr)
		}
	})
	conn, err := grpc.NewClient(
		"passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := pb.NewContentProcessingServiceClient(conn)
	ctx := metadata.AppendToOutgoingContext(f.ctx, "authorization", "Bearer "+token)
	httpStatus, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"url","url":"https://example.com/`+uuid.New().String()+`"}`,
		"application/json",
		"new-url",
	)
	if httpStatus != http.StatusCreated {
		t.Fatal(httpStatus, string(body))
	}
	var capture struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if err = json.Unmarshal(body, &capture); err != nil {
		t.Fatal(err)
	}
	intent, err := repo.GetProcessingIntent(f.ctx, capture.ItemID)
	if err != nil {
		t.Fatal(err)
	}
	target := &pb.ProcessingTarget{
		ItemId:     capture.ItemID.String(),
		RunId:      intent.State().RunID.String(),
		Generation: 1,
	}
	attempt := &pb.ProcessingAttempt{
		Target:       target,
		AttemptNo:    1,
		AttemptToken: uuid.New().String(),
		Phase:        pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT,
	}
	if _, err = client.BeginProcessing(f.ctx, &pb.BeginProcessingRequest{Attempt: attempt}); status.Code(err) != codes.Unauthenticated {
		t.Fatal("unauthorized RPC accepted", err)
	}
	begun, err := client.BeginProcessing(ctx, &pb.BeginProcessingRequest{Attempt: attempt})
	if err != nil ||
		begun.GetStatus() != pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED ||
		!strings.HasPrefix(begun.GetSource().GetOriginalUrl(), "https://example.com/") {
		t.Fatal(begun, err)
	}
	attempt = &pb.ProcessingAttempt{
		Target:       target,
		AttemptNo:    2,
		AttemptToken: uuid.New().String(),
		Phase:        pb.ProcessingPhase_PROCESSING_PHASE_DELIVER,
	}
	begun, err = client.BeginProcessing(ctx, &pb.BeginProcessingRequest{Attempt: attempt})
	if err != nil || begun.GetSource() != nil {
		t.Fatal("delivery RPC disclosed input", begun, err)
	}
	result := &pb.ProcessingResult{
		SchemaVersion: 1,
		Outcome:       pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
		Metadata:      &pb.EnrichmentMetadata{Title: "Accepted grpc title"},
		PlainText:     "grpcBodyIdentifier accepted searchable body",
		Coverage: &pb.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		Limitations:      []pb.ProcessingLimitation{pb.ProcessingLimitation_PROCESSING_LIMITATION_PARSER_ERROR},
		ExtractorVersion: "test-v1",
	}
	digest, err := contract.ResultDigest(result)
	if err != nil {
		t.Fatal(err)
	}
	request := &pb.ApplyProcessingResultRequest{
		Attempt:     attempt,
		ResultId:    uuid.New().String(),
		PayloadHash: digest[:],
		Result:      result,
	}
	applied, err := client.ApplyProcessingResult(ctx, request)
	if err != nil ||
		applied.GetStatus() != pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_APPLIED ||
		applied.GetSnapshotDecision() != pb.SnapshotDecision_SNAPSHOT_DECISION_ACCEPTED {
		t.Fatal(applied, err)
	}
	request.Attempt.AttemptToken = uuid.New().String()
	replay, err := client.ApplyProcessingResult(ctx, request)
	if err != nil || replay.GetStatus() != pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_ALREADY_APPLIED {
		t.Fatal("RPC replay failed", replay, err)
	}
	path := "/api/v1/items/" + capture.ItemID.String()
	httpStatus, _, body = f.call(t, f.server, http.MethodGet, path, "", "", "")
	if httpStatus != http.StatusOK ||
		!strings.Contains(string(body), result.PlainText) ||
		!strings.Contains(string(body), `"generation":1`) {
		t.Fatal("accepted RPC result missing in detail", httpStatus, string(body))
	}
	httpStatus, _, body = f.call(t, f.server, http.MethodGet, "/api/v1/items/search?q=grpcBodyIdentifier", "", "", "")
	if httpStatus != http.StatusOK ||
		!strings.Contains(string(body), capture.ItemID.String()) ||
		strings.Contains(string(body), "plain_text") {
		t.Fatal("accepted RPC body missing in Search", httpStatus, string(body))
	}
	httpStatus, _, body = f.call(t, f.server, http.MethodPost, path+"/processing/retry", "", "", "retry")
	if httpStatus != http.StatusAccepted {
		t.Fatal(httpStatus, string(body))
	}
	stale, err := client.ApplyProcessingResult(ctx, request)
	if err != nil ||
		stale.GetStatus() != pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_STALE ||
		stale.GetStaleReason() != pb.ProcessingStaleReason_PROCESSING_STALE_REASON_RUN {
		t.Fatal("old run replayed after Retry", stale, err)
	}
	current, err := repo.GetProcessingIntent(f.ctx, capture.ItemID)
	if err != nil {
		t.Fatal(err)
	}
	newTarget := &pb.ProcessingTarget{
		ItemId:     capture.ItemID.String(),
		RunId:      current.State().RunID.String(),
		Generation: 2,
	}
	attempt = &pb.ProcessingAttempt{
		Target:       newTarget,
		AttemptNo:    1,
		AttemptToken: uuid.New().String(),
		Phase:        pb.ProcessingPhase_PROCESSING_PHASE_DELIVER,
	}
	if _, err = client.BeginProcessing(ctx, &pb.BeginProcessingRequest{Attempt: attempt}); err != nil {
		t.Fatal(err)
	}
	failed := &pb.ProcessingResult{
		SchemaVersion:    1,
		Outcome:          pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED,
		Coverage:         &pb.EnrichmentCoverage{},
		ErrorCode:        pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT,
		ExtractorVersion: "test-v1",
	}
	digest, err = contract.ResultDigest(failed)
	if err != nil {
		t.Fatal(err)
	}
	failedRequest := &pb.ApplyProcessingResultRequest{
		Attempt:     attempt,
		ResultId:    uuid.New().String(),
		PayloadHash: digest[:],
		Result:      failed,
	}
	retained, err := client.ApplyProcessingResult(ctx, failedRequest)
	if err != nil || retained.GetSnapshotDecision() != pb.SnapshotDecision_SNAPSHOT_DECISION_RETAINED {
		t.Fatal(retained, err)
	}
	states, err := client.GetProcessingStates(
		ctx,
		&pb.GetProcessingStatesRequest{Targets: []*pb.ProcessingTarget{target, newTarget}},
	)
	if err != nil ||
		len(states.GetStates()) != 2 ||
		states.States[0].GetStatus() != pb.ProcessingTargetStatus_PROCESSING_TARGET_STATUS_OBSOLETE ||
		states.States[0].GetReceipt() != nil ||
		states.States[1].GetReceipt().GetResultId() != failedRequest.ResultId {
		t.Fatal(states, err)
	}
	httpStatus, _, body = f.call(t, f.server, http.MethodGet, path, "", "", "")
	if httpStatus != http.StatusOK ||
		!strings.Contains(string(body), result.PlainText) ||
		!strings.Contains(string(body), `"state":"failed"`) {
		t.Fatal("failed RPC result degraded read model", httpStatus, string(body))
	}
	httpStatus, _, body = f.call(t, f.server, http.MethodDelete, path, "", "", "")
	if httpStatus != http.StatusNoContent {
		t.Fatal(httpStatus, string(body))
	}
	if _, err = client.ApplyProcessingResult(ctx, failedRequest); status.Code(err) != codes.NotFound {
		t.Fatal("late RPC resurrected deleted Item", err)
	}
}
