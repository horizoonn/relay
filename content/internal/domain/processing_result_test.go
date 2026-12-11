package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/horizoonn/relay/content/internal/domain"
)

func readyProcessingResult() domain.ProcessingResult {
	return domain.ProcessingResult{
		Outcome: domain.ProcessingOutcomeReady,
		Metadata: domain.EnrichmentMetadata{
			Title:        "Полезная статья",
			Description:  "Описание",
			Author:       "Автор",
			SiteName:     "Блог",
			ImageURL:     "https://example.com/image.jpg",
			FaviconURL:   "https://example.com/favicon.ico",
			CanonicalURL: "https://example.com/article",
			PublishedAt:  time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
		},
		PlainText: "Статья\n\n  code: preserve indentation\n",
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		ExtractorVersion: "readability/normalizer-v1",
	}
}

func failedProcessingResult() domain.ProcessingResult {
	return domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeFailed,
		ErrorCode:        domain.ProcessingErrorFetchTimeout,
		ExtractorVersion: "readability/normalizer-v1",
	}
}

func TestProcessingResultValidCoverage(t *testing.T) {
	t.Parallel()
	full := readyProcessingResult()
	metadata := full
	metadata.PlainText, metadata.Coverage.BodyAvailable = "", false
	body := full
	body.Metadata, body.Coverage.MetadataAvailable = domain.EnrichmentMetadata{}, false
	truncated := full
	truncated.Coverage.TextTruncated = true
	truncated.Limitations = []domain.ProcessingLimitation{domain.LimitationTextTruncated}
	limited := metadata
	limited.Limitations = []domain.ProcessingLimitation{domain.LimitationParserTimeout, domain.LimitationBodyRejected}
	for _, tt := range []struct {
		name   string
		result domain.ProcessingResult
	}{
		{
			name:   "full",
			result: full,
		},
		{
			name:   "metadata only",
			result: metadata,
		},
		{
			name:   "body only",
			result: body,
		},
		{
			name:   "truncated body",
			result: truncated,
		},
		{
			name:   "limited metadata",
			result: limited,
		},
		{
			name:   "failed",
			result: failedProcessingResult(),
		},
		{
			name: "absent published time with UTC location",
			result: func() domain.ProcessingResult {
				r := failedProcessingResult()
				r.Metadata.PublishedAt = time.Time{}.In(time.UTC)
				return r
			}(),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.result.Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProcessingResultRejectsInvalidData(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(*domain.ProcessingResult)
	}{
		{
			name:   "missing outcome",
			change: func(r *domain.ProcessingResult) { r.Outcome = "" },
		},
		{
			name:   "unknown outcome",
			change: func(r *domain.ProcessingResult) { r.Outcome = "partial" },
		},
		{
			name:   "ready with error",
			change: func(r *domain.ProcessingResult) { r.ErrorCode = domain.ProcessingErrorFetchTimeout },
		},
		{
			name:   "ready without coverage",
			change: func(r *domain.ProcessingResult) { r.Coverage = domain.EnrichmentCoverage{} },
		},
		{
			name: "failed with coverage",
			change: func(r *domain.ProcessingResult) {
				r.Outcome = domain.ProcessingOutcomeFailed
				r.ErrorCode = domain.ProcessingErrorFetchTimeout
			},
		},
		{
			name:   "failed without error",
			change: func(r *domain.ProcessingResult) { *r = failedProcessingResult(); r.ErrorCode = "" },
		},
		{
			name:   "unknown error code",
			change: func(r *domain.ProcessingResult) { *r = failedProcessingResult(); r.ErrorCode = "raw upstream message" },
		},
		{
			name: "duplicate limitation",
			change: func(r *domain.ProcessingResult) {
				r.Limitations = []domain.ProcessingLimitation{
					domain.LimitationParserError,
					domain.LimitationParserError,
				}
			},
		},
		{
			name: "publication year above wire range",
			change: func(r *domain.ProcessingResult) {
				r.Metadata.PublishedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			},
		},
		{
			name: "publication year below wire range",
			change: func(r *domain.ProcessingResult) {
				r.Metadata.PublishedAt = time.Date(0, 12, 31, 23, 59, 59, 0, time.UTC)
			},
		},
		{
			name: "offset crosses upper wire boundary",
			change: func(r *domain.ProcessingResult) {
				r.Metadata.PublishedAt = time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("west", -3600))
			},
		},
		{
			name:   "unknown limitation",
			change: func(r *domain.ProcessingResult) { r.Limitations = []domain.ProcessingLimitation{"unknown"} },
		},
		{
			name:   "missing extractor version",
			change: func(r *domain.ProcessingResult) { r.ExtractorVersion = "" },
		},
		{
			name:   "blank extractor version",
			change: func(r *domain.ProcessingResult) { r.ExtractorVersion = " \n" },
		},
		{
			name:   "invalid UTF-8 extractor version",
			change: func(r *domain.ProcessingResult) { r.ExtractorVersion = "\xff" },
		},
		{
			name:   "metadata flag without metadata",
			change: func(r *domain.ProcessingResult) { r.Metadata = domain.EnrichmentMetadata{} },
		},
		{
			name:   "metadata without flag",
			change: func(r *domain.ProcessingResult) { r.Coverage.MetadataAvailable = false },
		},
		{
			name:   "body flag without text",
			change: func(r *domain.ProcessingResult) { r.PlainText = "" },
		},
		{
			name:   "text without body flag",
			change: func(r *domain.ProcessingResult) { r.Coverage.BodyAvailable = false },
		},
		{
			name: "truncation without body",
			change: func(r *domain.ProcessingResult) {
				r.PlainText = ""
				r.Coverage.BodyAvailable = false
				r.Coverage.TextTruncated = true
				r.Limitations = []domain.ProcessingLimitation{domain.LimitationTextTruncated}
			},
		},
		{
			name:   "truncation without limitation",
			change: func(r *domain.ProcessingResult) { r.Coverage.TextTruncated = true },
		},
		{
			name: "limitation without truncation",
			change: func(r *domain.ProcessingResult) {
				r.Limitations = []domain.ProcessingLimitation{domain.LimitationTextTruncated}
			},
		},
		{
			name:   "blank title",
			change: func(r *domain.ProcessingResult) { r.Metadata.Title = " \n" },
		},
		{
			name:   "invalid UTF-8 title",
			change: func(r *domain.ProcessingResult) { r.Metadata.Title = "\xff" },
		},
		{
			name:   "title NUL",
			change: func(r *domain.ProcessingResult) { r.Metadata.Title = "title\x00" },
		},
		{
			name:   "blank text",
			change: func(r *domain.ProcessingResult) { r.PlainText = " \n\t" },
		},
		{
			name:   "invalid UTF-8 text",
			change: func(r *domain.ProcessingResult) { r.PlainText = "\xff" },
		},
		{
			name:   "text NUL",
			change: func(r *domain.ProcessingResult) { r.PlainText = "text\x00" },
		},
		{
			name:   "relative metadata URL",
			change: func(r *domain.ProcessingResult) { r.Metadata.ImageURL = "/image.jpg" },
		},
		{
			name:   "credential in URL",
			change: func(r *domain.ProcessingResult) { r.Metadata.FaviconURL = "https://user:password@example.com/icon" },
		},
		{
			name:   "unsupported URL scheme",
			change: func(r *domain.ProcessingResult) { r.Metadata.CanonicalURL = "javascript:alert(1)" },
		},
		{
			name:   "URL without host",
			change: func(r *domain.ProcessingResult) { r.Metadata.ImageURL = "https:///image" },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := readyProcessingResult()
			tt.change(&result)
			if err := result.Validate(); !errors.Is(err, domain.ErrInvalidProcessingResult) {
				t.Fatalf("Validate() error = %v; want ErrInvalidProcessingResult", err)
			}
		})
	}
}

func TestProcessingResultLimits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		limit int
		unit  string
		set   func(*domain.ProcessingResult, string)
	}{
		{
			name:  "title runes",
			limit: 512,
			unit:  "я",
			set:   func(r *domain.ProcessingResult, s string) { r.Metadata.Title = s },
		},
		{
			name:  "site name runes",
			limit: 256,
			unit:  "я",
			set:   func(r *domain.ProcessingResult, s string) { r.Metadata.SiteName = s },
		},
		{
			name:  "author runes",
			limit: 256,
			unit:  "я",
			set:   func(r *domain.ProcessingResult, s string) { r.Metadata.Author = s },
		},
		{
			name:  "description bytes",
			limit: 4096,
			unit:  "я",
			set:   func(r *domain.ProcessingResult, s string) { r.Metadata.Description = s },
		},
		{
			name:  "body bytes",
			limit: 131072,
			unit:  "я",
			set:   func(r *domain.ProcessingResult, s string) { r.PlainText = s },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := readyProcessingResult()
			tt.set(&result, strings.Repeat(tt.unit, tt.limit))
			if err := result.Validate(); err != nil {
				t.Fatalf("value at limit: %v", err)
			}
			tt.set(&result, strings.Repeat(tt.unit, tt.limit+1))
			if err := result.Validate(); !errors.Is(err, domain.ErrInvalidProcessingResult) {
				t.Fatalf("value above limit: %v", err)
			}
		})
	}
	for _, field := range []string{"image", "favicon", "canonical"} {
		t.Run(field+" URL bytes", func(t *testing.T) {
			t.Parallel()
			result := readyProcessingResult()
			prefix := "https://example.com/"
			value := prefix + strings.Repeat("a", 4096-len(prefix))
			set := func(value string) {
				switch field {
				case "image":
					result.Metadata.ImageURL = value
				case "favicon":
					result.Metadata.FaviconURL = value
				case "canonical":
					result.Metadata.CanonicalURL = value
				}
			}
			set(value)
			if err := result.Validate(); err != nil {
				t.Fatalf("URL at limit: %v", err)
			}
			set(value + "a")
			if err := result.Validate(); !errors.Is(err, domain.ErrInvalidProcessingResult) {
				t.Fatalf("URL above limit: %v", err)
			}
		})
	}
}
