package domain

import (
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"
)

const (
	MaxTextBytes        = 256 << 10
	MaxDescriptionBytes = 8 << 10
	MaxTitleRunes       = 512
	MaxNameRunes        = 256
	MaxSourceURLBytes   = 8192
	MaxFinalURLBytes    = 3 * MaxSourceURLBytes
	MaxMetadataURLBytes = 4096
)

type Outcome string

const (
	OutcomeReady  Outcome = "ready"
	OutcomeFailed Outcome = "failed"
)

type Limitation string

const (
	LimitationParserTimeout Limitation = "parser_timeout"
	LimitationParserError   Limitation = "parser_error"
	LimitationBodyRejected  Limitation = "body_rejected"
	LimitationTextTruncated Limitation = "text_truncated"
)

type ErrorCode string

const (
	ErrorInvalidURL           ErrorCode = "invalid_url"
	ErrorBlockedDestination   ErrorCode = "blocked_destination"
	ErrorFetchTimeout         ErrorCode = "fetch_timeout"
	ErrorFetchUnavailable     ErrorCode = "fetch_unavailable"
	ErrorHTTPAccessDenied     ErrorCode = "http_access_denied"
	ErrorHTTPNotFound         ErrorCode = "http_not_found"
	ErrorHTTPRateLimited      ErrorCode = "http_rate_limited"
	ErrorUnsupportedMediaType ErrorCode = "unsupported_media_type"
	ErrorResponseTooLarge     ErrorCode = "response_too_large"
	ErrorParserTimeout        ErrorCode = "parser_timeout"
	ErrorParserError          ErrorCode = "parser_error"
	ErrorNoUsefulContent      ErrorCode = "no_useful_content"
	ErrorInternalError        ErrorCode = "internal_error"
)

type Metadata struct {
	Title        string
	Description  string
	SiteName     string
	Author       string
	ImageURL     string
	FaviconURL   string
	CanonicalURL string
	PublishedAt  time.Time
}

func (m Metadata) HasValues() bool {
	return m.Title != "" || m.Description != "" || m.SiteName != "" || m.Author != "" ||
		m.ImageURL != "" || m.FaviconURL != "" || m.CanonicalURL != "" || !m.PublishedAt.IsZero()
}

type Coverage struct {
	MetadataAvailable bool
	BodyAvailable     bool
	TextTruncated     bool
}

type Result struct {
	Outcome          Outcome
	Metadata         Metadata
	PlainText        string
	Coverage         Coverage
	Limitations      []Limitation
	ExtractorVersion string
	ErrorCode        ErrorCode
}

var (
	ErrInvalidResult = errors.New("invalid extraction result")
	ErrParserTimeout = errors.New("parser timeout")
	ErrParserFailed  = errors.New("parser process failed")
)

type StoredResult struct {
	RunID     uuid.UUID
	ID        uuid.UUID
	Result    Result
	Hash      [32]byte
	CreatedAt time.Time
}

type WebDocument struct {
	FinalURL  string
	MediaType string
	HTML      []byte
}

type FetchError struct {
	Code       ErrorCode
	Retryable  bool
	RetryAfter time.Duration
}

func (e *FetchError) Error() string { return "fetch: " + string(e.Code) }

func (r Result) Validate() error {
	if r.ExtractorVersion == "" || !validText(r.ExtractorVersion, 0, 0) ||
		!validText(r.PlainText, MaxTextBytes, 0) ||
		r.Coverage.MetadataAvailable != r.Metadata.HasValues() ||
		r.Coverage.BodyAvailable != (r.PlainText != "") ||
		(r.Coverage.TextTruncated && !r.Coverage.BodyAvailable) {
		return ErrInvalidResult
	}
	if err := r.validateOutcome(); err != nil {
		return err
	}
	if err := r.Metadata.validate(); err != nil {
		return err
	}
	return r.validateLimitations()
}

func (r Result) validateOutcome() error {
	switch r.Outcome {
	case OutcomeReady:
		if (!r.Coverage.MetadataAvailable && !r.Coverage.BodyAvailable) || r.ErrorCode != "" {
			return ErrInvalidResult
		}
	case OutcomeFailed:
		if !r.ErrorCode.Valid() || r.Coverage != (Coverage{}) {
			return ErrInvalidResult
		}
	default:
		return ErrInvalidResult
	}
	return nil
}

func (m Metadata) validate() error {
	if !validText(m.Title, 0, MaxTitleRunes) ||
		!validText(m.Description, MaxDescriptionBytes, 0) ||
		!validText(m.SiteName, 0, MaxNameRunes) || !validText(m.Author, 0, MaxNameRunes) {
		return ErrInvalidResult
	}
	for _, value := range []string{m.ImageURL, m.FaviconURL, m.CanonicalURL} {
		if !validMetadataURL(value) {
			return ErrInvalidResult
		}
	}
	if year := m.PublishedAt.UTC().Year(); !m.PublishedAt.IsZero() && (year < 1 || year > 9999) {
		return ErrInvalidResult
	}
	return nil
}

func (r Result) validateLimitations() error {
	seen := make(map[Limitation]bool, 4)
	for _, limitation := range r.Limitations {
		if seen[limitation] {
			return ErrInvalidResult
		}
		switch limitation {
		case LimitationParserTimeout, LimitationParserError, LimitationBodyRejected, LimitationTextTruncated:
		default:
			return ErrInvalidResult
		}
		seen[limitation] = true
	}
	if r.Coverage.TextTruncated != seen[LimitationTextTruncated] {
		return ErrInvalidResult
	}
	return nil
}

func validText(value string, maxBytes, maxRunes int) bool {
	return value == "" || (utf8.ValidString(value) && !strings.ContainsRune(value, '\x00') && strings.TrimSpace(value) != "" &&
		(maxBytes == 0 || len(value) <= maxBytes) && (maxRunes == 0 || utf8.RuneCountInString(value) <= maxRunes))
}

func validMetadataURL(value string) bool {
	if value == "" {
		return true
	}
	if !validText(value, MaxMetadataURLBytes, 0) {
		return false
	}
	target, err := url.Parse(value)
	return err == nil &&
		(target.Scheme == "http" ||
			target.Scheme == "https") &&
		target.Hostname() != "" &&
		target.User == nil &&
		target.Opaque == ""
}

func (c ErrorCode) Valid() bool {
	switch c {
	case ErrorInvalidURL,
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
		ErrorInternalError:
		return true
	default:
		return false
	}
}
