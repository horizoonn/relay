package resultproto

import (
	"bytes"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestResultProtoRoundTripAndCanonicalHash(t *testing.T) {
	t.Parallel()
	published := time.Date(2026, 10, 1, 12, 30, 0, 0, time.UTC)
	ready := domain.Result{
		Outcome: domain.OutcomeReady,
		Metadata: domain.Metadata{
			Title:        "Relay Architecture",
			Description:  "Overview",
			SiteName:     "Relay",
			Author:       "Ilyas",
			ImageURL:     "https://example.com/cover.png",
			FaviconURL:   "https://example.com/favicon.ico",
			CanonicalURL: "https://example.com/relay",
			PublishedAt:  published,
		},
		PlainText: "Body text",
		Coverage: domain.Coverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
			TextTruncated:     true,
		},
		Limitations:      []domain.Limitation{domain.LimitationTextTruncated, domain.LimitationParserTimeout},
		ExtractorVersion: "relay-parser-v1",
	}

	wire := ToProto(ready)
	hash1, err := contract.ResultDigest(wire)
	if err != nil {
		t.Fatalf("ResultDigest: %v", err)
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(wire)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	decoded, err := FromProto(wire)
	if err != nil {
		t.Fatalf("FromProto: %v", err)
	}
	rewire := ToProto(decoded)
	hash2, err := contract.ResultDigest(rewire)
	if err != nil {
		t.Fatalf("second ResultDigest: %v", err)
	}
	reencoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(rewire)
	if err != nil {
		t.Fatalf("second Marshal: %v", err)
	}
	if hash1 != hash2 || !bytes.Equal(encoded, reencoded) {
		t.Fatal("round-trip changed canonical bytes or digest")
	}

	for _, code := range []domain.ErrorCode{
		domain.ErrorInvalidURL,
		domain.ErrorBlockedDestination,
		domain.ErrorFetchTimeout,
		domain.ErrorFetchUnavailable,
		domain.ErrorHTTPAccessDenied,
		domain.ErrorHTTPNotFound,
		domain.ErrorHTTPRateLimited,
		domain.ErrorUnsupportedMediaType,
		domain.ErrorResponseTooLarge,
		domain.ErrorParserTimeout,
		domain.ErrorParserError,
		domain.ErrorNoUsefulContent,
		domain.ErrorInternalError,
	} {
		failed := domain.Result{
			Outcome:          domain.OutcomeFailed,
			ErrorCode:        code,
			ExtractorVersion: "relay-worker-v1",
		}
		got, err := FromProto(ToProto(failed))
		if err != nil || got.ErrorCode != code || got.Outcome != domain.OutcomeFailed {
			t.Fatalf("error code %q round-trip = (%+v, %v)", code, got, err)
		}
	}
}
