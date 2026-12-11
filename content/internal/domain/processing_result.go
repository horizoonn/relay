package domain

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

type ProcessingErrorCode string

const (
	ProcessingErrorInvalidURL           ProcessingErrorCode = "invalid_url"
	ProcessingErrorBlockedDestination   ProcessingErrorCode = "blocked_destination"
	ProcessingErrorFetchTimeout         ProcessingErrorCode = "fetch_timeout"
	ProcessingErrorFetchUnavailable     ProcessingErrorCode = "fetch_unavailable"
	ProcessingErrorHTTPAccessDenied     ProcessingErrorCode = "http_access_denied"
	ProcessingErrorHTTPNotFound         ProcessingErrorCode = "http_not_found"
	ProcessingErrorHTTPRateLimited      ProcessingErrorCode = "http_rate_limited"
	ProcessingErrorUnsupportedMediaType ProcessingErrorCode = "unsupported_media_type"
	ProcessingErrorResponseTooLarge     ProcessingErrorCode = "response_too_large"
	ProcessingErrorParserTimeout        ProcessingErrorCode = "parser_timeout"
	ProcessingErrorParserError          ProcessingErrorCode = "parser_error"
	ProcessingErrorNoUsefulContent      ProcessingErrorCode = "no_useful_content"
	ProcessingErrorInternal             ProcessingErrorCode = "internal_error"
)

func (c ProcessingErrorCode) valid() bool {
	switch c {
	case ProcessingErrorInvalidURL, ProcessingErrorBlockedDestination,
		ProcessingErrorFetchTimeout, ProcessingErrorFetchUnavailable,
		ProcessingErrorHTTPAccessDenied, ProcessingErrorHTTPNotFound,
		ProcessingErrorHTTPRateLimited, ProcessingErrorUnsupportedMediaType,
		ProcessingErrorResponseTooLarge, ProcessingErrorParserTimeout,
		ProcessingErrorParserError, ProcessingErrorNoUsefulContent, ProcessingErrorInternal:
		return true
	default:
		return false
	}
}

type EnrichmentMetadata struct {
	Title        string
	Description  string
	SiteName     string
	Author       string
	ImageURL     string
	FaviconURL   string
	CanonicalURL string
	PublishedAt  time.Time
}

type ProcessingResult struct {
	Outcome          ProcessingOutcome
	Metadata         EnrichmentMetadata
	PlainText        string
	Coverage         EnrichmentCoverage
	Limitations      []ProcessingLimitation
	ExtractorVersion string
	ErrorCode        ProcessingErrorCode
}

func (r ProcessingResult) Validate() error {
	if !validProcessingString(r.ExtractorVersion, 0, 0) || r.ExtractorVersion == "" {
		return fmt.Errorf("%w: missing or invalid extractor version", ErrInvalidProcessingResult)
	}
	if !validProcessingLimitations(r.Limitations) {
		return fmt.Errorf("%w: unknown or duplicate limitation", ErrInvalidProcessingResult)
	}
	if err := r.validateOutcome(); err != nil {
		return err
	}
	if err := r.Metadata.validate(); err != nil {
		return err
	}
	if !validProcessingString(r.PlainText, 256*1024, 0) {
		return fmt.Errorf("%w: invalid or oversized text", ErrInvalidProcessingResult)
	}
	if r.Coverage.MetadataAvailable != r.Metadata.hasValues() ||
		r.Coverage.BodyAvailable != (r.PlainText != "") {
		return fmt.Errorf("%w: data and coverage disagree", ErrInvalidProcessingResult)
	}
	truncated := false
	for _, limitation := range r.Limitations {
		truncated = truncated || limitation == LimitationTextTruncated
	}
	if r.Coverage.TextTruncated != truncated {
		return fmt.Errorf("%w: truncation and limitations disagree", ErrInvalidProcessingResult)
	}
	return nil
}

func (r ProcessingResult) validateOutcome() error {
	switch r.Outcome {
	case ProcessingOutcomeReady:
		if r.ErrorCode != "" || !r.Coverage.valid() {
			return fmt.Errorf("%w: ready requires useful coverage and no error", ErrInvalidProcessingResult)
		}
	case ProcessingOutcomeFailed:
		if !r.ErrorCode.valid() || r.Coverage != (EnrichmentCoverage{}) {
			return fmt.Errorf("%w: failed requires an error and no useful coverage", ErrInvalidProcessingResult)
		}
	default:
		return fmt.Errorf("%w: unknown outcome", ErrInvalidProcessingResult)
	}
	return nil
}

func (m EnrichmentMetadata) hasValues() bool {
	return m.Title != "" || m.Description != "" || m.SiteName != "" || m.Author != "" ||
		m.ImageURL != "" || m.FaviconURL != "" || m.CanonicalURL != "" || !m.PublishedAt.IsZero()
}

func (m EnrichmentMetadata) validate() error {
	if year := m.PublishedAt.UTC().Year(); !m.PublishedAt.IsZero() && (year < 1 || year > 9999) {
		return fmt.Errorf("%w: publication time outside supported range", ErrInvalidProcessingResult)
	}
	if !validProcessingString(m.Title, 0, 512) ||
		!validProcessingString(m.Description, 8*1024, 0) ||
		!validProcessingString(m.SiteName, 0, 256) ||
		!validProcessingString(m.Author, 0, 256) {
		return fmt.Errorf("%w: invalid or oversized metadata", ErrInvalidProcessingResult)
	}
	for _, value := range []string{m.ImageURL, m.FaviconURL, m.CanonicalURL} {
		if !validEnrichmentURL(value) {
			return fmt.Errorf("%w: invalid metadata URL", ErrInvalidProcessingResult)
		}
	}
	return nil
}

func validProcessingString(value string, maxBytes, maxRunes int) bool {
	if value == "" {
		return true
	}
	return utf8.ValidString(value) && !strings.ContainsRune(value, '\x00') &&
		strings.TrimSpace(value) != "" && (maxBytes == 0 || len(value) <= maxBytes) &&
		(maxRunes == 0 || utf8.RuneCountInString(value) <= maxRunes)
}

func validEnrichmentURL(value string) bool {
	if value == "" {
		return true
	}
	if !validProcessingString(value, 4096, 0) {
		return false
	}
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && u.Opaque == ""
}
