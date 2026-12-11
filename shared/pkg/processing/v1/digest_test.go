package processingv1_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

func fixtureResult(t *testing.T) *pb.ProcessingResult {
	t.Helper()
	data, err := os.ReadFile("testdata/ready.protojson.json")
	if err != nil {
		t.Fatal(err)
	}
	var result pb.ProcessingResult
	if err := protojson.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return &result
}

func TestResultDigestGolden(t *testing.T) {
	t.Parallel()
	result := fixtureResult(t)
	wantJSON, err := os.ReadFile("testdata/ready.canonical.json")
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := os.ReadFile("testdata/ready.sha256")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := contract.CanonicalResultJSON(result)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(canonical, bytes.TrimSuffix(wantJSON, []byte("\n"))) {
		t.Fatalf("unexpected canonical JSON: %s", canonical)
	}
	digest, err := contract.ResultDigest(result)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(digest[:]) != strings.TrimSpace(string(wantHash)) {
		t.Fatalf("unexpected digest: %x", digest)
	}
}

func TestResultDigestIgnoresOrderUnknownFieldsAndAbsentMetadataRepresentation(t *testing.T) {
	t.Parallel()
	original := fixtureResult(t)
	before := proto.Clone(original)
	want, err := contract.ResultDigest(original)
	if err != nil {
		t.Fatal(err)
	}
	permuted := proto.Clone(original).(*pb.ProcessingResult)
	slices.Reverse(permuted.Limitations)
	permuted.ProtoReflect().SetUnknown([]byte{0xa0, 0x06, 0x01})
	got, err := contract.ResultDigest(permuted)
	if err != nil || got != want {
		t.Fatalf("equivalent result changed hash: %x, %v", got, err)
	}
	if !proto.Equal(original, before) {
		t.Fatal("digest mutated the input")
	}
	failed := &pb.ProcessingResult{
		SchemaVersion:    1,
		Outcome:          pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED,
		Coverage:         &pb.EnrichmentCoverage{},
		ErrorCode:        pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT,
		ExtractorVersion: "fixture-v1",
	}
	withoutMetadata, err := contract.ResultDigest(failed)
	if err != nil {
		t.Fatal(err)
	}
	failed.Metadata = &pb.EnrichmentMetadata{}
	withMetadata, err := contract.ResultDigest(failed)
	if err != nil || withMetadata != withoutMetadata {
		t.Fatal("empty metadata changed failed digest", err)
	}
	changed := proto.Clone(original).(*pb.ProcessingResult)
	changed.PlainText += "more"
	changedDigest, err := contract.ResultDigest(changed)
	if err != nil || changedDigest == want {
		t.Fatal("changed content did not change digest", err)
	}
}

func TestInvalidResultCannotBeHashed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(*pb.ProcessingResult)
	}{
		{
			name:   "version",
			change: func(r *pb.ProcessingResult) { r.SchemaVersion = 2 },
		},
		{
			name:   "outcome",
			change: func(r *pb.ProcessingResult) { r.Outcome = 99 },
		},
		{
			name:   "coverage",
			change: func(r *pb.ProcessingResult) { r.Coverage = nil },
		},
		{
			name:   "body",
			change: func(r *pb.ProcessingResult) { r.PlainText = "" },
		},
		{
			name:   "ready error",
			change: func(r *pb.ProcessingResult) { r.ErrorCode = pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT },
		},
		{
			name:   "unknown limitation",
			change: func(r *pb.ProcessingResult) { r.Limitations = []pb.ProcessingLimitation{99} },
		},
		{
			name:   "duplicate limitation",
			change: func(r *pb.ProcessingResult) { r.Limitations = append(r.Limitations, r.Limitations[0]) },
		},
		{
			name:   "truncation mismatch",
			change: func(r *pb.ProcessingResult) { r.Coverage.TextTruncated = false },
		},
		{
			name:   "title limit",
			change: func(r *pb.ProcessingResult) { r.Metadata.Title = strings.Repeat("я", 513) },
		},
		{
			name:   "body limit",
			change: func(r *pb.ProcessingResult) { r.PlainText = strings.Repeat("я", 131073) },
		},
		{
			name:   "invalid UTF-8",
			change: func(r *pb.ProcessingResult) { r.PlainText = "\xff" },
		},
		{
			name:   "NUL",
			change: func(r *pb.ProcessingResult) { r.PlainText = "bad\x00" },
		},
		{
			name:   "credentials URL",
			change: func(r *pb.ProcessingResult) { r.Metadata.ImageUrl = "https://user:secret@example.com" },
		},
		{
			name:   "relative URL",
			change: func(r *pb.ProcessingResult) { r.Metadata.ImageUrl = "/image" },
		},
		{
			name:   "invalid timestamp",
			change: func(r *pb.ProcessingResult) { r.Metadata.PublishedAt.Nanos = -1 },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := fixtureResult(t)
			tt.change(r)
			if _, err := contract.ResultDigest(r); !errors.Is(err, contract.ErrInvalidMessage) {
				t.Fatalf("digest error=%v", err)
			}
		})
	}
	if _, err := contract.ResultDigest(nil); !errors.Is(err, contract.ErrInvalidMessage) {
		t.Fatal("nil result accepted", err)
	}
}
