package postgres

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestResultStorageRoundTripAndSharedDigest(t *testing.T) {
	t.Parallel()
	cases := []domain.Result{
		domain.RecoveryFailureResult(),
		{
			Outcome: domain.OutcomeReady,
			Metadata: domain.Metadata{
				Title:       "Русская статья",
				PublishedAt: time.Date(2020, 1, 2, 12, 0, 0, 123, time.FixedZone("fixture", 3600)),
			},
			PlainText: "Полезный текст",
			Coverage: domain.Coverage{
				MetadataAvailable: true,
				BodyAvailable:     true,
				TextTruncated:     true,
			},
			Limitations:      []domain.Limitation{domain.LimitationTextTruncated, domain.LimitationBodyRejected},
			ExtractorVersion: "fixture-v1",
		},
		{
			Outcome:          domain.OutcomeFailed,
			Coverage:         domain.Coverage{},
			ErrorCode:        domain.ErrorParserError,
			ExtractorVersion: "fixture-v1",
		},
	}
	for _, result := range cases {
		payload, hash, err := EncodeResult(result)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeResult(payload, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		again, againHash, err := EncodeResult(got)
		if err != nil || againHash != hash || !bytes.Equal(again, payload) {
			t.Fatal("storage roundtrip changed identity", err)
		}
		var wire pb.ProcessingResult
		if decodeErr := proto.Unmarshal(payload, &wire); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		want, err := contract.ResultDigest(&wire)
		if err != nil || want != hash {
			t.Fatal("hash differs from shared", err)
		}
		badHash := hash
		badHash[0] ^= 1
		if _, err := DecodeResult(payload, badHash[:]); !errors.Is(err, domain.ErrCorruptResult) {
			t.Fatal("wrong digest accepted", err)
		}
		if _, err := DecodeResult([]byte{255}, hash[:]); !errors.Is(err, domain.ErrCorruptResult) {
			t.Fatal("corrupt protobuf accepted", err)
		}
	}
	tooLarge := domain.RecoveryFailureResult()
	tooLarge.ExtractorVersion = strings.Repeat("x", MaxResultPayloadBytes)
	if _, _, err := EncodeResult(tooLarge); !errors.Is(err, domain.ErrInvalidResult) {
		t.Fatal("oversized envelope accepted", err)
	}
}
