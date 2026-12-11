package resultproto

import (
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func ToProto(r domain.Result) *pb.ProcessingResult {
	m := r.Metadata
	wire := &pb.ProcessingResult{
		SchemaVersion: 1,
		Outcome:       outcomeToProto(r.Outcome),
		Metadata: &pb.EnrichmentMetadata{
			Title:        m.Title,
			Description:  m.Description,
			SiteName:     m.SiteName,
			Author:       m.Author,
			ImageUrl:     m.ImageURL,
			FaviconUrl:   m.FaviconURL,
			CanonicalUrl: m.CanonicalURL,
		},
		PlainText: r.PlainText,
		Coverage: &pb.EnrichmentCoverage{
			MetadataAvailable: r.Coverage.MetadataAvailable,
			BodyAvailable:     r.Coverage.BodyAvailable,
			TextTruncated:     r.Coverage.TextTruncated,
		},
		ExtractorVersion: r.ExtractorVersion,
		ErrorCode:        errorCodeToProto(r.ErrorCode),
	}
	if !m.PublishedAt.IsZero() {
		wire.Metadata.PublishedAt = timestamppb.New(m.PublishedAt.UTC())
	}
	for _, l := range r.Limitations {
		wire.Limitations = append(wire.Limitations, limitationToProto(l))
	}
	return wire
}

func FromProto(wire *pb.ProcessingResult) (domain.Result, error) {
	m := wire.GetMetadata()
	c := wire.GetCoverage()
	r := domain.Result{
		Outcome: outcomeFromProto(wire.GetOutcome()),
		Metadata: domain.Metadata{
			Title:        m.GetTitle(),
			Description:  m.GetDescription(),
			SiteName:     m.GetSiteName(),
			Author:       m.GetAuthor(),
			ImageURL:     m.GetImageUrl(),
			FaviconURL:   m.GetFaviconUrl(),
			CanonicalURL: m.GetCanonicalUrl(),
		},
		PlainText: wire.GetPlainText(),
		Coverage: domain.Coverage{
			MetadataAvailable: c.GetMetadataAvailable(),
			BodyAvailable:     c.GetBodyAvailable(),
			TextTruncated:     c.GetTextTruncated(),
		},
		ExtractorVersion: wire.GetExtractorVersion(),
		ErrorCode:        errorCodeFromProto(wire.GetErrorCode()),
	}
	if m.GetPublishedAt() != nil {
		r.Metadata.PublishedAt = m.GetPublishedAt().AsTime()
	}
	for _, l := range wire.GetLimitations() {
		r.Limitations = append(r.Limitations, limitationFromProto(l))
	}
	return r, r.Validate()
}

func outcomeToProto(o domain.Outcome) pb.ProcessingOutcome {
	switch o {
	case domain.OutcomeReady:
		return pb.ProcessingOutcome_PROCESSING_OUTCOME_READY
	case domain.OutcomeFailed:
		return pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED
	default:
		return pb.ProcessingOutcome_PROCESSING_OUTCOME_UNSPECIFIED
	}
}

func outcomeFromProto(o pb.ProcessingOutcome) domain.Outcome {
	switch o {
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_READY:
		return domain.OutcomeReady
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_FAILED:
		return domain.OutcomeFailed
	case pb.ProcessingOutcome_PROCESSING_OUTCOME_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}

func limitationToProto(l domain.Limitation) pb.ProcessingLimitation {
	switch l {
	case domain.LimitationParserTimeout:
		return pb.ProcessingLimitation_PROCESSING_LIMITATION_PARSER_TIMEOUT
	case domain.LimitationParserError:
		return pb.ProcessingLimitation_PROCESSING_LIMITATION_PARSER_ERROR
	case domain.LimitationBodyRejected:
		return pb.ProcessingLimitation_PROCESSING_LIMITATION_BODY_REJECTED
	case domain.LimitationTextTruncated:
		return pb.ProcessingLimitation_PROCESSING_LIMITATION_TEXT_TRUNCATED
	default:
		return pb.ProcessingLimitation_PROCESSING_LIMITATION_UNSPECIFIED
	}
}

func limitationFromProto(l pb.ProcessingLimitation) domain.Limitation {
	switch l {
	case pb.ProcessingLimitation_PROCESSING_LIMITATION_PARSER_TIMEOUT:
		return domain.LimitationParserTimeout
	case pb.ProcessingLimitation_PROCESSING_LIMITATION_PARSER_ERROR:
		return domain.LimitationParserError
	case pb.ProcessingLimitation_PROCESSING_LIMITATION_BODY_REJECTED:
		return domain.LimitationBodyRejected
	case pb.ProcessingLimitation_PROCESSING_LIMITATION_TEXT_TRUNCATED:
		return domain.LimitationTextTruncated
	case pb.ProcessingLimitation_PROCESSING_LIMITATION_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}

func errorCodeToProto(c domain.ErrorCode) pb.ProcessingErrorCode {
	switch c {
	case domain.ErrorInvalidURL:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_INVALID_URL
	case domain.ErrorBlockedDestination:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_BLOCKED_DESTINATION
	case domain.ErrorFetchTimeout:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT
	case domain.ErrorFetchUnavailable:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_UNAVAILABLE
	case domain.ErrorHTTPAccessDenied:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_ACCESS_DENIED
	case domain.ErrorHTTPNotFound:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_NOT_FOUND
	case domain.ErrorHTTPRateLimited:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_RATE_LIMITED
	case domain.ErrorUnsupportedMediaType:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSUPPORTED_MEDIA_TYPE
	case domain.ErrorResponseTooLarge:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_RESPONSE_TOO_LARGE
	case domain.ErrorParserTimeout:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_PARSER_TIMEOUT
	case domain.ErrorParserError:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_PARSER_ERROR
	case domain.ErrorNoUsefulContent:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_NO_USEFUL_CONTENT
	case domain.ErrorInternalError:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_INTERNAL_ERROR
	default:
		return pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED
	}
}

func errorCodeFromProto(c pb.ProcessingErrorCode) domain.ErrorCode {
	switch c {
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_INVALID_URL:
		return domain.ErrorInvalidURL
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_BLOCKED_DESTINATION:
		return domain.ErrorBlockedDestination
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_TIMEOUT:
		return domain.ErrorFetchTimeout
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_FETCH_UNAVAILABLE:
		return domain.ErrorFetchUnavailable
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_ACCESS_DENIED:
		return domain.ErrorHTTPAccessDenied
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_NOT_FOUND:
		return domain.ErrorHTTPNotFound
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_HTTP_RATE_LIMITED:
		return domain.ErrorHTTPRateLimited
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSUPPORTED_MEDIA_TYPE:
		return domain.ErrorUnsupportedMediaType
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_RESPONSE_TOO_LARGE:
		return domain.ErrorResponseTooLarge
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_PARSER_TIMEOUT:
		return domain.ErrorParserTimeout
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_PARSER_ERROR:
		return domain.ErrorParserError
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_NO_USEFUL_CONTENT:
		return domain.ErrorNoUsefulContent
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_INTERNAL_ERROR:
		return domain.ErrorInternalError
	case pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED:
		return ""
	default:
		return ""
	}
}
