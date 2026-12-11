package contentgrpc

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

type rpcServer struct {
	pb.UnimplementedContentProcessingServiceServer
	token  string
	begin  func(context.Context, *pb.BeginProcessingRequest) (*pb.BeginProcessingResponse, error)
	apply  func(*pb.ApplyProcessingResultRequest) (*pb.ApplyProcessingResultResponse, error)
	states func(*pb.GetProcessingStatesRequest) (*pb.GetProcessingStatesResponse, error)
}

func (s *rpcServer) BeginProcessing(
	ctx context.Context,
	r *pb.BeginProcessingRequest,
) (*pb.BeginProcessingResponse, error) {
	if got := metadata.ValueFromIncomingContext(ctx, "authorization"); len(got) != 1 || got[0] != "Bearer "+s.token {
		return nil, status.Error(codes.Unauthenticated, "private secret in server message")
	}
	return s.begin(ctx, r)
}

func (s *rpcServer) ApplyProcessingResult(
	_ context.Context,
	r *pb.ApplyProcessingResultRequest,
) (*pb.ApplyProcessingResultResponse, error) {
	return s.apply(r)
}

func TestClientTLSAuthorizationCanonicalDeliveryAndDeadlines(t *testing.T) {
	originalURL := "https://example.com/private/" + strings.Repeat("a", 4500)
	certificateServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer certificateServer.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certificateServer.Certificate())
	token := uuid.New().String()
	blockedTarget := uuid.New().String()
	blockedEntered := make(chan struct{}, 1)
	server := &rpcServer{
		token: token,
		begin: func(ctx context.Context, r *pb.BeginProcessingRequest) (*pb.BeginProcessingResponse, error) {
			if r.GetAttempt().GetTarget().GetItemId() == blockedTarget {
				blockedEntered <- struct{}{}
				<-ctx.Done()
				return nil, status.Error(codes.DeadlineExceeded, "private timeout details")
			}
			if err := contract.ValidateBeginRequest(r); err != nil {
				t.Fatal(err)
			}
			return &pb.BeginProcessingResponse{
				Status:           pb.BeginProcessingStatus_BEGIN_PROCESSING_STATUS_STARTED,
				CurrentAttemptNo: r.Attempt.AttemptNo,
				Source:           &pb.SourceURL{OriginalUrl: originalURL},
			}, nil
		},
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: certificateServer.TLS.Certificates,
	})))
	pb.RegisterContentProcessingServiceServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(func() { grpcServer.Stop(); _ = listener.Close() })
	config := Config{
		Address: listener.Addr().String(),
		Token:   token,
		TLS: &tls.Config{
			MinVersion: tls.VersionTLS13,
			RootCAs:    roots,
		},
		Timeout: time.Second,
	}
	client, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	target := domain.Target{
		ItemID:     uuid.New(),
		RunID:      uuid.New(),
		Generation: 2,
	}
	attempt := domain.Attempt{
		RunID:  target.RunID,
		Number: 4,
		Token:  uuid.New(),
		Phase:  domain.PhaseExtract,
	}
	begun, err := client.Begin(t.Context(), target, attempt)
	if err != nil || begun.OriginalURL != originalURL || begun.Status != workflow.BeginStarted {
		t.Fatal(begun, err)
	}
	badConfig := config
	badConfig.Token = uuid.New().String()
	bad, err := New(badConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bad.Close() }()
	if _, authErr := bad.Begin(t.Context(), target, attempt); !errors.Is(authErr, workflow.ErrContentConfiguration) ||
		strings.Contains(authErr.Error(), "private") {
		t.Fatal("unsafe authorization error", authErr)
	}
	result := domain.Result{
		Outcome: domain.OutcomeReady,
		Metadata: domain.Metadata{
			Title:       "Статья",
			PublishedAt: time.Date(2026, 10, 15, 12, 0, 0, 123, time.FixedZone("east", 10800)),
		},
		PlainText: "Useful body",
		Coverage: domain.Coverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		ExtractorVersion: "test-v1",
	}
	payload, hash, err := postgres.EncodeResult(result)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := postgres.DecodeResult(payload, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	stored := domain.StoredResult{
		RunID:  target.RunID,
		ID:     uuid.New(),
		Result: restored,
		Hash:   hash,
	}
	server.apply = func(r *pb.ApplyProcessingResultRequest) (*pb.ApplyProcessingResultResponse, error) {
		if validateErr := contract.ValidateApplyRequest(r); validateErr != nil {
			t.Fatal("client changed canonical identity", validateErr)
		}
		wire, marshalErr := proto.MarshalOptions{Deterministic: true}.Marshal(r.Result)
		if marshalErr != nil || !bytes.Equal(wire, payload) {
			t.Fatal("outgoing result differs from stored payload", marshalErr)
		}
		if r.ResultId != stored.ID.String() || r.Result.Metadata.PublishedAt.AsTime() != result.Metadata.PublishedAt.UTC() {
			t.Fatal("delivery identity changed")
		}
		return &pb.ApplyProcessingResultResponse{
			Status: pb.ApplyProcessingResultStatus_APPLY_PROCESSING_RESULT_STATUS_ALREADY_APPLIED,
		}, nil
	}
	attempt.Phase = domain.PhaseDeliver
	if outcome, applyErr := client.Apply(t.Context(), target, attempt, stored); applyErr != nil ||
		outcome != workflow.ApplyAccepted {
		t.Fatal(outcome, applyErr)
	}
	client.timeout = time.Second
	blocked := target
	blocked.ItemID, err = uuid.Parse(blockedTarget)
	if err != nil {
		t.Fatal(err)
	}
	if _, deadlineErr := client.Begin(t.Context(), blocked, attempt); !errors.Is(deadlineErr, workflow.ErrContentUnavailable) {
		t.Fatal("RPC deadline not enforced", deadlineErr)
	}
	select {
	case <-blockedEntered:
	default:
		t.Fatal("deadline did not reach the server")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, cancelErr := client.Begin(ctx, target, attempt); !errors.Is(cancelErr, context.Canceled) {
		t.Fatal("caller cancellation was not preserved", cancelErr)
	}
	untrustedConfig := config
	untrustedConfig.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	untrusted, err := New(untrustedConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = untrusted.Close() }()
	if _, err := untrusted.Begin(t.Context(), target, attempt); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
}

func TestClientRejectsUnsafeConfiguration(t *testing.T) {
	for _, cfg := range []Config{
		{
			Address: "content:9090",
			Token:   uuid.New().String(),
			Timeout: time.Second,
		},
		{
			Address:       "content:9090",
			Token:         "short",
			Timeout:       time.Second,
			AllowInsecure: true,
		},
		{
			Address: "content:9090",
			Token:   uuid.New().String(),
			Timeout: time.Second,
			TLS:     &tls.Config{InsecureSkipVerify: true},
		},
	} {
		if c, err := New(cfg); err == nil {
			_ = c.Close()
			t.Fatal("unsafe client config accepted")
		}
	}
}
