package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestResultValidate(t *testing.T) {
	t.Parallel()
	valid := Result{
		Outcome:          OutcomeReady,
		Metadata:         Metadata{Title: "Useful title"},
		Coverage:         Coverage{MetadataAvailable: true},
		ExtractorVersion: "test-v1",
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		change func(*Result)
	}{
		{
			name:   "missing version",
			change: func(r *Result) { r.ExtractorVersion = "" },
		},
		{
			name:   "unknown outcome",
			change: func(r *Result) { r.Outcome = "unknown" },
		},
		{
			name:   "ready error",
			change: func(r *Result) { r.ErrorCode = ErrorParserError },
		},
		{
			name:   "metadata coverage mismatch",
			change: func(r *Result) { r.Coverage.MetadataAvailable = false },
		},
		{
			name:   "body coverage mismatch",
			change: func(r *Result) { r.Coverage.BodyAvailable = true },
		},
		{
			name:   "whitespace body",
			change: func(r *Result) { r.PlainText = "\n\t"; r.Coverage.BodyAvailable = true },
		},
		{
			name:   "invalid UTF8",
			change: func(r *Result) { r.Metadata.Title = "\xff" },
		},
		{
			name:   "NUL metadata",
			change: func(r *Result) { r.Metadata.Author = "Alice\x00" },
		},
		{
			name:   "title limit",
			change: func(r *Result) { r.Metadata.Title = strings.Repeat("я", MaxTitleRunes+1) },
		},
		{
			name:   "description limit",
			change: func(r *Result) { r.Metadata.Description = strings.Repeat("a", MaxDescriptionBytes+1) },
		},
		{
			name:   "body limit",
			change: func(r *Result) { r.PlainText = strings.Repeat("a", MaxTextBytes+1); r.Coverage.BodyAvailable = true },
		},
		{
			name:   "URL credentials",
			change: func(r *Result) { r.Metadata.ImageURL = "https://user:password@example.com/a" },
		},
		{
			name:   "URL scheme",
			change: func(r *Result) { r.Metadata.CanonicalURL = "javascript:alert(1)" },
		},
		{
			name:   "date range",
			change: func(r *Result) { r.Metadata.PublishedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
		},
		{
			name:   "unknown limitation",
			change: func(r *Result) { r.Limitations = []Limitation{"unknown"} },
		},
		{
			name:   "duplicate limitation",
			change: func(r *Result) { r.Limitations = []Limitation{LimitationBodyRejected, LimitationBodyRejected} },
		},
		{
			name: "truncation without body",
			change: func(r *Result) {
				r.Coverage.TextTruncated = true
				r.Limitations = []Limitation{LimitationTextTruncated}
			},
		},
		{
			name:   "truncation mismatch",
			change: func(r *Result) { r.Limitations = []Limitation{LimitationTextTruncated} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := valid
			tt.change(&result)
			if err := result.Validate(); !errors.Is(err, ErrInvalidResult) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestTerminalResultShapes(t *testing.T) {
	t.Parallel()
	valid := []Result{
		{
			Outcome:          OutcomeFailed,
			ErrorCode:        ErrorNoUsefulContent,
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:          OutcomeFailed,
			ErrorCode:        ErrorParserError,
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:          OutcomeReady,
			PlainText:        "Body",
			Coverage:         Coverage{BodyAvailable: true},
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:   OutcomeReady,
			PlainText: "Body",
			Coverage: Coverage{
				BodyAvailable: true,
				TextTruncated: true,
			},
			Limitations:      []Limitation{LimitationTextTruncated},
			ExtractorVersion: "test-v1",
		},
	}
	for _, result := range valid {
		if err := result.Validate(); err != nil {
			t.Fatalf("shape %+v: %v", result, err)
		}
	}
	invalid := []Result{
		{
			Outcome:          OutcomeReady,
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:          OutcomeFailed,
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:          OutcomeFailed,
			ErrorCode:        "unknown",
			ExtractorVersion: "test-v1",
		},
		{
			Outcome:          OutcomeFailed,
			ErrorCode:        ErrorParserError,
			Metadata:         Metadata{Title: "Data"},
			Coverage:         Coverage{MetadataAvailable: true},
			ExtractorVersion: "test-v1",
		},
	}
	for _, result := range invalid {
		if err := result.Validate(); !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("invalid shape accepted: %+v", result)
		}
	}
}

func TestWorkerFailureCodesAreClosed(t *testing.T) {
	t.Parallel()
	for _, code := range []ErrorCode{
		ErrorInvalidURL,
		ErrorBlockedDestination,
		ErrorFetchTimeout,
		ErrorFetchUnavailable,
		ErrorHTTPAccessDenied,
		ErrorHTTPNotFound,
		ErrorHTTPRateLimited,
		ErrorUnsupportedMediaType,
		ErrorResponseTooLarge,
		ErrorParserTimeout,
		ErrorParserError,
		ErrorNoUsefulContent,
		ErrorInternalError,
	} {
		if err := (Result{
			Outcome:          OutcomeFailed,
			ErrorCode:        code,
			ExtractorVersion: "relay-worker-v1",
		}).Validate(); err != nil {
			t.Fatal(code, err)
		}
	}
	if ErrorCode("unknown").Valid() {
		t.Fatal("unknown worker failure accepted")
	}
}
