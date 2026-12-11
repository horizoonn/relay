package processingv1

import (
	"crypto/sha256"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

type canonicalMetadata struct {
	Title        *string `json:"title"`
	Description  *string `json:"description"`
	SiteName     *string `json:"site_name"`
	Author       *string `json:"author"`
	ImageURL     *string `json:"image_url"`
	FaviconURL   *string `json:"favicon_url"`
	CanonicalURL *string `json:"canonical_url"`
	PublishedAt  *string `json:"published_at"`
}

type canonicalCoverage struct {
	MetadataAvailable bool `json:"metadata_available"`
	BodyAvailable     bool `json:"body_available"`
	TextTruncated     bool `json:"text_truncated"`
}

type canonicalResult struct {
	SchemaVersion    uint32            `json:"schema_version"`
	Outcome          string            `json:"outcome"`
	Metadata         canonicalMetadata `json:"metadata"`
	PlainText        *string           `json:"plain_text"`
	Coverage         canonicalCoverage `json:"coverage"`
	Limitations      []string          `json:"limitations"`
	ExtractorVersion string            `json:"extractor_version"`
	ErrorCode        *string           `json:"error_code"`
}

// CanonicalResultJSON is schema v1's fixed-order UTF-8 JSON, without whitespace or
// a trailing newline. Absent values use null, limitations are sorted, and timestamps
// use UTC RFC3339Nano. It never serializes protobuf unknown fields or attempt identity.
// This is not protojson or protobuf deterministic encoding; either could evolve independently.
func CanonicalResultJSON(result *pb.ProcessingResult) ([]byte, error) {
	if err := ValidateResult(result); err != nil {
		return nil, err
	}
	metadata := result.GetMetadata()
	var publishedAt *string
	if published := metadata.GetPublishedAt(); published != nil {
		value := published.AsTime().UTC().Format(time.RFC3339Nano)
		publishedAt = &value
	}
	limitations := make([]string, 0, len(result.GetLimitations()))
	for _, limitation := range result.GetLimitations() {
		limitations = append(limitations, strings.ToLower(strings.TrimPrefix(limitation.String(), "PROCESSING_LIMITATION_")))
	}
	slices.Sort(limitations)
	var errorCode *string
	if result.GetErrorCode() != pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED {
		value := strings.ToLower(strings.TrimPrefix(result.GetErrorCode().String(), "PROCESSING_ERROR_CODE_"))
		errorCode = &value
	}
	coverage := result.GetCoverage()
	canonical := canonicalResult{
		SchemaVersion: processingSchemaV1,
		Outcome:       strings.ToLower(strings.TrimPrefix(result.GetOutcome().String(), "PROCESSING_OUTCOME_")),
		Metadata: canonicalMetadata{
			Title:        optionalString(metadata.GetTitle()),
			Description:  optionalString(metadata.GetDescription()),
			SiteName:     optionalString(metadata.GetSiteName()),
			Author:       optionalString(metadata.GetAuthor()),
			ImageURL:     optionalString(metadata.GetImageUrl()),
			FaviconURL:   optionalString(metadata.GetFaviconUrl()),
			CanonicalURL: optionalString(metadata.GetCanonicalUrl()),
			PublishedAt:  publishedAt,
		},
		PlainText: optionalString(result.GetPlainText()),
		Coverage: canonicalCoverage{
			MetadataAvailable: coverage.GetMetadataAvailable(),
			BodyAvailable:     coverage.GetBodyAvailable(),
			TextTruncated:     coverage.GetTextTruncated(),
		},
		Limitations:      limitations,
		ExtractorVersion: result.GetExtractorVersion(),
		ErrorCode:        errorCode,
	}
	return json.Marshal(canonical)
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func ResultDigest(result *pb.ProcessingResult) ([sha256.Size]byte, error) {
	canonical, err := CanonicalResultJSON(result)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(canonical), nil
}
