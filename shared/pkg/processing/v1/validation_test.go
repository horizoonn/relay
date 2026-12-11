package processingv1_test

import (
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

func validAttempt() *pb.ProcessingAttempt {
	return &pb.ProcessingAttempt{
		Target: &pb.ProcessingTarget{
			ItemId:     "00000000-0000-0000-0000-000000000001",
			RunId:      "00000000-0000-0000-0000-000000000002",
			Generation: 1,
		},
		AttemptNo:    1,
		AttemptToken: "00000000-0000-0000-0000-000000000003",
		Phase:        pb.ProcessingPhase_PROCESSING_PHASE_DELIVER,
	}
}

func TestProcessingRequestValidation(t *testing.T) {
	t.Parallel()
	attempt := validAttempt()
	if err := contract.ValidateBeginRequest(&pb.BeginProcessingRequest{Attempt: attempt}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		change func(*pb.ProcessingAttempt)
	}{
		{
			name:   "nil target",
			change: func(a *pb.ProcessingAttempt) { a.Target = nil },
		},
		{
			name:   "invalid item",
			change: func(a *pb.ProcessingAttempt) { a.Target.ItemId = "not-uuid" },
		},
		{
			name:   "nil UUID",
			change: func(a *pb.ProcessingAttempt) { a.Target.RunId = "00000000-0000-0000-0000-000000000000" },
		},
		{
			name:   "zero generation",
			change: func(a *pb.ProcessingAttempt) { a.Target.Generation = 0 },
		},
		{
			name:   "negative generation",
			change: func(a *pb.ProcessingAttempt) { a.Target.Generation = -1 },
		},
		{
			name:   "zero attempt",
			change: func(a *pb.ProcessingAttempt) { a.AttemptNo = 0 },
		},
		{
			name:   "token",
			change: func(a *pb.ProcessingAttempt) { a.AttemptToken = "" },
		},
		{
			name:   "phase",
			change: func(a *pb.ProcessingAttempt) { a.Phase = 99 },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := proto.Clone(attempt).(*pb.ProcessingAttempt)
			tt.change(a)
			if err := contract.ValidateAttempt(a); !errors.Is(err, contract.ErrInvalidMessage) {
				t.Fatal(err)
			}
		})
	}
	if err := contract.ValidateBeginRequest(nil); !errors.Is(err, contract.ErrInvalidMessage) {
		t.Fatal("nil begin accepted", err)
	}
	for _, count := range []int{0, 1, 100, 101} {
		request := &pb.GetProcessingStatesRequest{}
		for range count {
			request.Targets = append(request.Targets, attempt.Target)
		}
		err := contract.ValidateStatesRequest(request)
		if (count == 0 || count == 101) != errors.Is(err, contract.ErrInvalidMessage) {
			t.Fatalf("batch %d error=%v", count, err)
		}
	}
	if err := contract.ValidateStatesRequest(&pb.GetProcessingStatesRequest{Targets: []*pb.ProcessingTarget{nil}}); !errors.Is(err, contract.ErrInvalidMessage) {
		t.Fatal("nil batch target accepted", err)
	}
}

func TestApplyRequestBindsPayloadHashAndDelivery(t *testing.T) {
	t.Parallel()
	result := fixtureResult(t)
	digest, err := contract.ResultDigest(result)
	if err != nil {
		t.Fatal(err)
	}
	request := &pb.ApplyProcessingResultRequest{
		Attempt:     validAttempt(),
		ResultId:    "00000000-0000-0000-0000-000000000004",
		PayloadHash: digest[:],
		Result:      result,
	}
	if err := contract.ValidateApplyRequest(request); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		change func(*pb.ApplyProcessingResultRequest)
	}{
		{
			name:   "tampered payload",
			change: func(r *pb.ApplyProcessingResultRequest) { r.Result.PlainText += "more" },
		},
		{
			name:   "tampered hash",
			change: func(r *pb.ApplyProcessingResultRequest) { r.PayloadHash[0] ^= 1 },
		},
		{
			name:   "short hash",
			change: func(r *pb.ApplyProcessingResultRequest) { r.PayloadHash = r.PayloadHash[:31] },
		},
		{
			name:   "missing result ID",
			change: func(r *pb.ApplyProcessingResultRequest) { r.ResultId = "" },
		},
		{
			name: "extract attempt",
			change: func(r *pb.ApplyProcessingResultRequest) {
				r.Attempt.Phase = pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := proto.Clone(request).(*pb.ApplyProcessingResultRequest)
			tt.change(r)
			if err := contract.ValidateApplyRequest(r); !errors.Is(err, contract.ErrInvalidMessage) {
				t.Fatal(err)
			}
		})
	}
	request.Attempt.AttemptNo++
	request.Attempt.AttemptToken = "00000000-0000-0000-0000-000000000005"
	if err := contract.ValidateApplyRequest(request); err != nil {
		t.Fatal("delivery identity affected result hash", err)
	}
	if err := contract.ValidateApplyRequest(nil); !errors.Is(err, contract.ErrInvalidMessage) {
		t.Fatal("nil Apply accepted", err)
	}
}

func TestPublicationTimestampCannotAliasMissingDate(t *testing.T) {
	for _, title := range []string{"", "Useful title"} {
		t.Run(title, func(t *testing.T) {
			result := &pb.ProcessingResult{
				SchemaVersion: 1,
				Outcome:       pb.ProcessingOutcome_PROCESSING_OUTCOME_READY,
				Metadata: &pb.EnrichmentMetadata{
					Title:       title,
					PublishedAt: timestamppb.New(time.Time{}),
				},
				Coverage:         &pb.EnrichmentCoverage{MetadataAvailable: true},
				ExtractorVersion: "test-v1",
			}
			if err := contract.ValidateResult(result); !errors.Is(err, contract.ErrInvalidMessage) {
				t.Fatalf("zero publication timestamp accepted: %v", err)
			}
			result.Metadata.PublishedAt = timestamppb.New(time.Date(1, 1, 1, 0, 0, 0, 1000, time.UTC))
			if err := contract.ValidateResult(result); err != nil {
				t.Fatalf("nonzero year-one publication timestamp rejected: %v", err)
			}
		})
	}
}
