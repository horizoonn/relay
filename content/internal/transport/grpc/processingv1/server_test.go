package processingv1

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

type rpcStub struct {
	begin  func(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error)
	apply  func(context.Context, processing.ApplyCommand) (processing.ApplyResult, error)
	states func(context.Context, []processing.Target) ([]processing.TargetState, error)
}

func (s rpcStub) Begin(
	ctx context.Context,
	a domain.ProcessingAttempt,
) (processing.BeginResult, error) {
	return s.begin(ctx, a)
}

func (s rpcStub) Apply(
	ctx context.Context,
	c processing.ApplyCommand,
) (processing.ApplyResult, error) {
	return s.apply(ctx, c)
}

func (s rpcStub) States(
	ctx context.Context,
	targets []processing.Target,
) ([]processing.TargetState, error) {
	return s.states(ctx, targets)
}

func wireAttempt() *pb.ProcessingAttempt {
	return &pb.ProcessingAttempt{
		Target: &pb.ProcessingTarget{
			ItemId:     uuid.New().String(),
			RunId:      uuid.New().String(),
			Generation: 1,
		},
		AttemptNo:    1,
		AttemptToken: uuid.New().String(),
		Phase:        pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT,
	}
}

func wireApply(t *testing.T) *pb.ApplyProcessingResultRequest {
	t.Helper()
	attempt := wireAttempt()
	attempt.Phase = pb.ProcessingPhase_PROCESSING_PHASE_DELIVER
	result := &pb.ProcessingResult{
		SchemaVersion: 1,
		Outcome:       pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
		Metadata: &pb.EnrichmentMetadata{
			Title:       "Title",
			Author:      "Author",
			PublishedAt: timestamppb.New(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)),
		},
		PlainText: "Accepted body",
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
	return &pb.ApplyProcessingResultRequest{
		Attempt:     attempt,
		ResultId:    uuid.New().String(),
		PayloadHash: digest[:],
		Result:      result,
	}
}

type testServerOptions struct {
	Token          string
	TLS            *tls.Config
	AllowInsecure  bool
	RequestTimeout time.Duration
}

func newTestServer(handler *Handler, options testServerOptions, log *zap.Logger) (*grpc.Server, error) {
	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        []grpcserver.ServicePolicy{Policy(options.Token)},
		TLS:             options.TLS,
		AllowInsecure:   options.AllowInsecure,
		RequestTimeout:  options.RequestTimeout,
		MaxRecvMsgBytes: MaxRecvMsgBytes,
		MaxSendMsgBytes: MaxSendMsgBytes,
	}, log)
	if err != nil {
		return nil, err
	}
	if err := Register(server, handler); err != nil {
		return nil, err
	}
	return server, nil
}

func startRPCServer(t *testing.T, stub UseCases, options testServerOptions) string {
	t.Helper()
	server, err := newTestServer(NewHandler(stub), options, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
	})
	return listener.Addr().String()
}

func rpcClient(
	t *testing.T,
	address string,
	creds credentials.TransportCredentials,
) pb.ContentProcessingServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(
		"passthrough:///"+address,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(2*MaxSendMsgBytes)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pb.NewContentProcessingServiceClient(conn)
}

func rpcContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	t.Cleanup(cancel)
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+strings.Repeat("t", 32))
}

func insecureOptions() testServerOptions {
	return testServerOptions{
		Token:          strings.Repeat("t", 32),
		AllowInsecure:  true,
		RequestTimeout: time.Second,
	}
}

func TestGRPCAuthenticationLimitsAndDeadlines(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	stub := rpcStub{begin: func(_ context.Context, _ domain.ProcessingAttempt) (processing.BeginResult, error) {
		calls.Add(1)
		return processing.BeginResult{Status: processing.BeginStarted}, nil
	}}
	address := startRPCServer(t, stub, insecureOptions())
	client := rpcClient(t, address, insecure.NewCredentials())
	request := &pb.BeginProcessingRequest{Attempt: wireAttempt()}
	for _, auth := range [][]string{
		nil,
		{"Bearer wrong"},
		{"Basic " + strings.Repeat("t", 32)},
		{
			"Bearer " + strings.Repeat("t", 32),
			"Bearer " + strings.Repeat("t", 32),
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		ctx = metadata.NewOutgoingContext(ctx, metadata.MD{"authorization": auth})
		_, err := client.BeginProcessing(ctx, request)
		cancel()
		if status.Code(err) != codes.Unauthenticated || calls.Load() != 0 {
			t.Fatal("invalid credential reached use case", status.Code(err), calls.Load())
		}
	}
	if _, err := client.BeginProcessing(rpcContext(t), request); err != nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	huge := &pb.BeginProcessingRequest{Attempt: wireAttempt()}
	huge.Attempt.AttemptToken = strings.Repeat("x", MaxRecvMsgBytes+1)
	if _, err := client.BeginProcessing(rpcContext(t), huge); status.Code(err) != codes.ResourceExhausted || calls.Load() != 1 {
		t.Fatal("request cap not enforced", err)
	}
	options := insecureOptions()
	options.RequestTimeout = 50 * time.Millisecond
	bounded := rpcStub{begin: func(ctx context.Context, _ domain.ProcessingAttempt) (processing.BeginResult, error) {
		<-ctx.Done()
		return processing.BeginResult{}, ctx.Err()
	}}
	boundedAddress := startRPCServer(t, bounded, options)
	if _, err := rpcClient(t, boundedAddress, insecure.NewCredentials()).BeginProcessing(rpcContext(t), request); status.Code(err) != codes.DeadlineExceeded {
		t.Fatal("server deadline missing", err)
	}
	oversized := rpcStub{begin: func(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error) {
		return processing.BeginResult{
			Status: processing.BeginStarted,
			Source: &domain.Source{OriginalURL: strings.Repeat("x", MaxSendMsgBytes+1)},
		}, nil
	}}
	largeAddress := startRPCServer(t, oversized, insecureOptions())
	if _, err := rpcClient(t, largeAddress, insecure.NewCredentials()).BeginProcessing(rpcContext(t), request); status.Code(err) != codes.ResourceExhausted {
		t.Fatal("response cap missing", err)
	}
}

func TestGRPCApplyValidationMappingAndErrors(t *testing.T) {
	t.Parallel()
	request := wireApply(t)
	var calls atomic.Int32
	stub := rpcStub{apply: func(_ context.Context, command processing.ApplyCommand) (processing.ApplyResult, error) {
		calls.Add(1)
		c := command.Completion
		if c.Attempt.Phase != domain.ProcessingDeliver ||
			c.ResultID.String() != request.ResultId ||
			c.ResultHash != [sha256.Size]byte(request.PayloadHash) ||
			c.Result.Metadata.Title != "Title" ||
			!c.Result.Metadata.PublishedAt.Equal(request.Result.Metadata.PublishedAt.AsTime()) ||
			c.Result.Limitations[0] != domain.LimitationParserError {
			t.Error("wire/domain mapping lost fields", c)
		}
		return processing.ApplyResult{
			Decision:         domain.ProcessingApplied,
			SnapshotDecision: domain.SnapshotAccepted,
		}, nil
	}}
	address := startRPCServer(t, stub, insecureOptions())
	client := rpcClient(t, address, insecure.NewCredentials())
	response, err := client.ApplyProcessingResult(rpcContext(t), request)
	if err != nil ||
		response.GetStatus() != pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_APPLIED ||
		response.GetSnapshotDecision() != pb.SnapshotDecision_SNAPSHOT_DECISION_ACCEPTED {
		t.Fatal(response, err)
	}
	request.PayloadHash[0] ^= 1
	if _, err = client.ApplyProcessingResult(rpcContext(t), request); status.Code(err) != codes.InvalidArgument ||
		calls.Load() != 1 {
		t.Fatal("tampered digest reached use case", err)
	}
	request.PayloadHash[0] ^= 1
	request.Attempt.Phase = pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT
	if _, err = client.ApplyProcessingResult(rpcContext(t), request); status.Code(err) != codes.InvalidArgument ||
		calls.Load() != 1 {
		t.Fatal("extract Apply reached use case", err)
	}
	for _, tc := range []struct {
		err  error
		code codes.Code
	}{{
		err:  itemusecase.ErrItemNotFound,
		code: codes.NotFound,
	}, {
		err:  domain.ErrProcessingResultConflict,
		code: codes.FailedPrecondition,
	}, {
		err:  errors.New("private URL and token"),
		code: codes.Internal,
	}} {
		mapped := rpcError(tc.err)
		if status.Code(mapped) != tc.code || strings.Contains(mapped.Error(), "private") {
			t.Fatal("incorrect or unsafe error mapping", mapped)
		}
	}
}

func TestGRPCStatesAndBeginDoNotExposeObsoleteInput(t *testing.T) {
	t.Parallel()
	stub := rpcStub{
		begin: func(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error) {
			return processing.BeginResult{
				Status: processing.BeginStaleRun,
				Source: &domain.Source{OriginalURL: "private"},
			}, nil
		},
		states: func(_ context.Context, targets []processing.Target) ([]processing.TargetState, error) {
			return []processing.TargetState{{
				Target:  targets[0],
				Status:  processing.TargetObsolete,
				Receipt: &processing.TerminalReceipt{ResultID: uuid.New()},
			}}, nil
		},
	}
	address := startRPCServer(t, stub, insecureOptions())
	client := rpcClient(t, address, insecure.NewCredentials())
	attempt := wireAttempt()
	begin, err := client.BeginProcessing(rpcContext(t), &pb.BeginProcessingRequest{Attempt: attempt})
	if err != nil ||
		begin.GetSource() != nil ||
		begin.GetStatus() != pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STALE_GENERATION {
		t.Fatal(begin, err)
	}
	states, err := client.GetProcessingStates(
		rpcContext(t),
		&pb.GetProcessingStatesRequest{Targets: []*pb.ProcessingTarget{attempt.Target}},
	)
	if err != nil ||
		len(states.GetStates()) != 1 ||
		states.States[0].GetReceipt() != nil ||
		states.States[0].GetCurrentAttemptNo() != 0 {
		t.Fatal("obsolete target disclosed receipt", states, err)
	}
	for _, request := range []*pb.GetProcessingStatesRequest{nil, {}, {Targets: make([]*pb.ProcessingTarget, 101)}} {
		if _, err := client.GetProcessingStates(rpcContext(t), request); status.Code(err) != codes.InvalidArgument {
			t.Fatal("unbounded states accepted", err)
		}
	}
}

func TestGRPCRequiresTLSAndVerifiesHostname(t *testing.T) {
	t.Parallel()
	stub := rpcStub{begin: func(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error) {
		return processing.BeginResult{Status: processing.BeginStarted}, nil
	}}
	options := insecureOptions()
	options.AllowInsecure = false
	if _, err := newTestServer(NewHandler(stub), options, zap.NewNop()); err == nil {
		t.Fatal("implicit plaintext accepted")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "content.test"},
		DNSNames:              []string{"content.test"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	options.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}},
	}
	address := startRPCServer(t, stub, options)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	client := rpcClient(t, address, credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		ServerName: "content.test",
	}))
	request := &pb.BeginProcessingRequest{Attempt: wireAttempt()}
	if _, err := client.BeginProcessing(rpcContext(t), request); err != nil {
		t.Fatal("verified TLS failed", err)
	}
	wrong := rpcClient(t, address, credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		ServerName: "wrong.test",
	}))
	if _, err := wrong.BeginProcessing(rpcContext(t), request); status.Code(err) != codes.Unavailable {
		t.Fatal("wrong server hostname accepted", err)
	}
	if _, err := rpcClient(t, address, insecure.NewCredentials()).BeginProcessing(rpcContext(t), request); status.Code(err) != codes.Unavailable {
		t.Fatal("TLS endpoint accepted plaintext", err)
	}
}

func TestGRPCTerminalReceiptMapping(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	hash := sha256.Sum256([]byte("immutable result"))
	receipt := &processing.TerminalReceipt{
		ResultID:         id,
		ResultHash:       hash,
		Outcome:          domain.ProcessingOutcomeFailed,
		SnapshotDecision: domain.SnapshotRetained,
	}
	stub := rpcStub{
		begin: func(context.Context, domain.ProcessingAttempt) (processing.BeginResult, error) {
			return processing.BeginResult{
				Status:           processing.BeginCompleted,
				CurrentAttemptNo: 3,
				Receipt:          receipt,
			}, nil
		},
		states: func(_ context.Context, targets []processing.Target) ([]processing.TargetState, error) {
			return []processing.TargetState{{
				Target:           targets[0],
				Status:           processing.TargetCurrent,
				State:            domain.ProcessingFailed,
				CurrentAttemptNo: 3,
				Receipt:          receipt,
			}}, nil
		},
	}
	address := startRPCServer(t, stub, insecureOptions())
	client := rpcClient(t, address, insecure.NewCredentials())
	attempt := wireAttempt()
	response, err := client.BeginProcessing(rpcContext(t), &pb.BeginProcessingRequest{Attempt: attempt})
	if err != nil {
		t.Fatalf("BeginProcessing() error: %v", err)
	}
	if got, want := response.GetStatus(), pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_ALREADY_COMPLETED; got != want {
		t.Errorf("BeginProcessing() status = %v, want %v", got, want)
	}
	if response.GetSource() != nil {
		t.Error("BeginProcessing() returned a source for a completed attempt")
	}
	wireReceipt := response.GetReceipt()
	if got, want := wireReceipt.GetResultId(), id.String(); got != want {
		t.Errorf("receipt result ID = %q, want %q", got, want)
	}
	if got, want := wireReceipt.GetSnapshotDecision(), pb.SnapshotDecision_SNAPSHOT_DECISION_RETAINED; got != want {
		t.Errorf("receipt snapshot decision = %v, want %v", got, want)
	}
	if got, want := wireReceipt.GetOutcome(), pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED; got != want {
		t.Errorf("receipt outcome = %v, want %v", got, want)
	}
	if got := wireReceipt.GetPayloadHash(); string(got) != string(hash[:]) {
		t.Errorf("receipt payload hash = %x, want %x", got, hash)
	}

	states, err := client.GetProcessingStates(rpcContext(t), &pb.GetProcessingStatesRequest{
		Targets: []*pb.ProcessingTarget{attempt.Target},
	})
	if err != nil {
		t.Fatalf("GetProcessingStates() error: %v", err)
	}
	if got := len(states.GetStates()); got != 1 {
		t.Fatalf("GetProcessingStates() returned %d states, want 1", got)
	}
	state := states.GetStates()[0]
	if got, want := state.GetState(), pb.ProcessingState_PROCESSING_STATE_FAILED; got != want {
		t.Errorf("processing state = %v, want %v", got, want)
	}
	if got := state.GetCurrentAttemptNo(); got != 3 {
		t.Errorf("current attempt = %d, want 3", got)
	}
	if got, want := state.GetReceipt().GetResultId(), id.String(); got != want {
		t.Errorf("state receipt result ID = %q, want %q", got, want)
	}
	failed := fromResult(&pb.ProcessingResult{
		Outcome:          pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED,
		ErrorCode:        pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT,
		Coverage:         &pb.EnrichmentCoverage{},
		ExtractorVersion: "test-v1",
	})
	if failed.ErrorCode != domain.ProcessingErrorFetchTimeout || failed.Outcome != domain.ProcessingOutcomeFailed {
		t.Fatal("failed result mapping lost enum values", failed)
	}
}

func TestPublicationTimestampValidationMatchesDomain(t *testing.T) {
	result := wireApply(t).Result
	result.Metadata.PublishedAt = timestamppb.New(time.Time{})
	if err := contract.ValidateResult(result); !errors.Is(err, contract.ErrInvalidMessage) {
		t.Fatalf("zero date passed wire validation: %v", err)
	}
	result.Metadata.PublishedAt = timestamppb.New(time.Date(1, 1, 1, 0, 0, 0, 1000, time.UTC))
	if err := contract.ValidateResult(result); err != nil {
		t.Fatal(err)
	}
	converted := fromResult(result)
	if err := converted.Validate(); err != nil || !converted.Metadata.PublishedAt.Equal(result.Metadata.PublishedAt.AsTime()) {
		t.Fatal("valid date lost during domain mapping", err)
	}
}
