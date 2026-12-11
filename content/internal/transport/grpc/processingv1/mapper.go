package processingv1

import (
	"strings"
	"uuid"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func fromTarget(t *pb.ProcessingTarget) processing.Target {
	return processing.Target{
		ItemID:     uuid.MustParse(t.GetItemId()),
		RunID:      uuid.MustParse(t.GetRunId()),
		Generation: t.GetGeneration(),
	}
}

func fromAttempt(a *pb.ProcessingAttempt) domain.ProcessingAttempt {
	target := fromTarget(a.GetTarget())
	phase := domain.ProcessingExtract
	if a.GetPhase() == pb.ProcessingPhase_PROCESSING_PHASE_DELIVER {
		phase = domain.ProcessingDeliver
	}
	return domain.ProcessingAttempt{
		ItemID:     target.ItemID,
		RunID:      target.RunID,
		Generation: target.Generation,
		Number:     a.GetAttemptNo(),
		Token:      uuid.MustParse(a.GetAttemptToken()),
		Phase:      phase,
	}
}

func fromResult(r *pb.ProcessingResult) domain.ProcessingResult {
	metadata := r.GetMetadata()
	coverage := r.GetCoverage()
	outcome := strings.ToLower(strings.TrimPrefix(r.GetOutcome().String(), "PROCESSING_OUTCOME_"))
	result := domain.ProcessingResult{
		Outcome: domain.ProcessingOutcome(outcome),
		Metadata: domain.EnrichmentMetadata{
			Title:        metadata.GetTitle(),
			Description:  metadata.GetDescription(),
			SiteName:     metadata.GetSiteName(),
			Author:       metadata.GetAuthor(),
			ImageURL:     metadata.GetImageUrl(),
			FaviconURL:   metadata.GetFaviconUrl(),
			CanonicalURL: metadata.GetCanonicalUrl(),
		},
		PlainText: r.GetPlainText(),
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: coverage.GetMetadataAvailable(),
			BodyAvailable:     coverage.GetBodyAvailable(),
			TextTruncated:     coverage.GetTextTruncated(),
		},
		Limitations:      make([]domain.ProcessingLimitation, 0, len(r.GetLimitations())),
		ExtractorVersion: r.GetExtractorVersion(),
	}
	if published := metadata.GetPublishedAt(); published != nil {
		result.Metadata.PublishedAt = published.AsTime().UTC()
	}
	for _, limitation := range r.GetLimitations() {
		name := strings.ToLower(strings.TrimPrefix(limitation.String(), "PROCESSING_LIMITATION_"))
		result.Limitations = append(result.Limitations, domain.ProcessingLimitation(name))
	}
	if r.GetErrorCode() != pb.ProcessingErrorCode_PROCESSING_ERROR_CODE_UNSPECIFIED {
		code := strings.ToLower(strings.TrimPrefix(r.GetErrorCode().String(), "PROCESSING_ERROR_CODE_"))
		result.ErrorCode = domain.ProcessingErrorCode(code)
	}
	return result
}

func toSnapshotDecision(d domain.SnapshotDecision) pb.SnapshotDecision {
	return pb.SnapshotDecision(pb.SnapshotDecision_value["SNAPSHOT_DECISION_"+strings.ToUpper(string(d))])
}

func toState(s domain.ProcessingState) pb.ProcessingState {
	return pb.ProcessingState(pb.ProcessingState_value["PROCESSING_STATE_"+strings.ToUpper(string(s))])
}

func toReceipt(r *processing.TerminalReceipt) *pb.ProcessingResultReceipt {
	if r == nil {
		return nil
	}
	outcomeKey := "PROCESSING_OUTCOME_" + strings.ToUpper(string(r.Outcome))
	return &pb.ProcessingResultReceipt{
		ResultId:         r.ResultID.String(),
		PayloadHash:      append([]byte(nil), r.ResultHash[:]...),
		Outcome:          pb.ProcessingOutcome(pb.ProcessingOutcome_value[outcomeKey]),
		SnapshotDecision: toSnapshotDecision(r.SnapshotDecision),
	}
}
