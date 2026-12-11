package processingv1

import (
	"net/url"
	"strings"
	"unicode/utf8"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

func ValidateResult(result *pb.ProcessingResult) error {
	if result.GetSchemaVersion() != processingSchemaV1 ||
		result.GetCoverage() == nil ||
		result.GetExtractorVersion() == "" ||
		!validText(result.GetExtractorVersion(), maxExtractorVersion, maxExtractorVersion) {
		return ErrInvalidMessage
	}
	coverage := result.GetCoverage()
	if coverage.GetTextTruncated() && !coverage.GetBodyAvailable() {
		return ErrInvalidMessage
	}
	if err := validateResultOutcome(result); err != nil {
		return err
	}
	if err := validateMetadata(result.GetMetadata(), coverage.GetMetadataAvailable()); err != nil {
		return err
	}
	if !validText(result.GetPlainText(), maxPlainTextBytes, 0) ||
		coverage.GetBodyAvailable() != (result.GetPlainText() != "") {
		return ErrInvalidMessage
	}
	return validateLimitations(result.GetLimitations(), coverage.GetTextTruncated())
}

func validateLimitations(limitations []pb.ProcessingLimitation, textTruncated bool) error {
	seen := make(map[pb.ProcessingLimitation]bool, len(limitations))
	for _, limitation := range limitations {
		if limitation == pb.ProcessingLimitation_PROCESSING_LIMITATION_UNSPECIFIED || seen[limitation] {
			return ErrInvalidMessage
		}
		if _, ok := pb.ProcessingLimitation_name[int32(limitation)]; !ok {
			return ErrInvalidMessage
		}
		seen[limitation] = true
	}
	if textTruncated != seen[pb.ProcessingLimitation_PROCESSING_LIMITATION_TEXT_TRUNCATED] {
		return ErrInvalidMessage
	}
	return nil
}

func validateResultOutcome(result *pb.ProcessingResult) error {
	coverage := result.GetCoverage()
	errorCode := result.GetErrorCode()
	switch result.GetOutcome() {
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_UNSPECIFIED:
		return ErrInvalidMessage
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_READY:
		hasContent := coverage.GetMetadataAvailable() || coverage.GetBodyAvailable()
		if !hasContent || errorCode != pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED {
			return ErrInvalidMessage
		}
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED:
		hasContent := coverage.GetMetadataAvailable() || coverage.GetBodyAvailable()
		if hasContent || errorCode == pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED {
			return ErrInvalidMessage
		}
		if _, ok := pb.ProcessingErrorCode_name[int32(errorCode)]; !ok {
			return ErrInvalidMessage
		}
	default:
		return ErrInvalidMessage
	}
	return nil
}

func validateMetadata(metadata *pb.EnrichmentMetadata, available bool) error {
	if !validText(metadata.GetTitle(), 0, maxTitleRunes) ||
		!validText(metadata.GetDescription(), maxDescriptionBytes, 0) ||
		!validText(metadata.GetAuthor(), 0, maxAuthorRunes) ||
		!validText(metadata.GetSiteName(), 0, maxSiteNameRunes) {
		return ErrInvalidMessage
	}
	urls := []string{
		metadata.GetImageUrl(),
		metadata.GetFaviconUrl(),
		metadata.GetCanonicalUrl(),
	}
	for _, value := range urls {
		if !validURL(value) {
			return ErrInvalidMessage
		}
	}
	if published := metadata.GetPublishedAt(); published != nil {
		if published.CheckValid() != nil || published.AsTime().IsZero() {
			return ErrInvalidMessage
		}
	}
	if available != hasAnyMetadata(metadata) {
		return ErrInvalidMessage
	}
	return nil
}

func hasAnyMetadata(metadata *pb.EnrichmentMetadata) bool {
	return metadata.GetTitle() != "" ||
		metadata.GetDescription() != "" ||
		metadata.GetAuthor() != "" ||
		metadata.GetSiteName() != "" ||
		metadata.GetImageUrl() != "" ||
		metadata.GetFaviconUrl() != "" ||
		metadata.GetCanonicalUrl() != "" ||
		metadata.GetPublishedAt() != nil
}

func validText(value string, maxBytes, maxRunes int) bool {
	if value == "" {
		return true
	}
	if !utf8.ValidString(value) ||
		strings.ContainsRune(value, '\x00') ||
		strings.TrimSpace(value) == "" {
		return false
	}
	if maxBytes > 0 && len(value) > maxBytes {
		return false
	}
	if maxRunes > 0 && utf8.RuneCountInString(value) > maxRunes {
		return false
	}
	return true
}

func validURL(value string) bool {
	if value == "" {
		return true
	}
	if !validText(value, maxMetadataURLBytes, 0) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	return (parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.Hostname() != "" &&
		parsed.User == nil &&
		parsed.Opaque == ""
}
