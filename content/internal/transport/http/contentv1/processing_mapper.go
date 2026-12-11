package contentv1

import (
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func toAPIProcessing(view *usecase.ProcessingView) contentapi.OptNilItemProcessing {
	if view == nil {
		return contentapi.OptNilItemProcessing{}
	}
	result := contentapi.ItemProcessing{
		RunID:       contentapi.ItemID(view.RunID),
		Generation:  view.Generation,
		State:       contentapi.ItemProcessingState(view.State),
		Limitations: toAPILimitations(view.Limitations),
		Outcome:     contentapi.NilProcessingOutcome{Null: true},
		ErrorCode:   contentapi.NilProcessingErrorCode{Null: true},
	}
	if view.Outcome != "" {
		result.Outcome = contentapi.NewNilProcessingOutcome(contentapi.ProcessingOutcome(view.Outcome))
	}
	if view.ErrorCode != "" {
		result.ErrorCode = contentapi.NewNilProcessingErrorCode(contentapi.ProcessingErrorCode(view.ErrorCode))
	}
	return contentapi.NewOptNilItemProcessing(result)
}

func toAPILimitations(values []domain.ProcessingLimitation) []contentapi.ProcessingLimitation {
	result := make([]contentapi.ProcessingLimitation, 0, len(values))
	for _, value := range values {
		result = append(result, contentapi.ProcessingLimitation(value))
	}
	return result
}

func toAPIEnrichment(view *usecase.EnrichmentSummary) contentapi.OptNilItemEnrichmentSummary {
	if view == nil {
		return contentapi.OptNilItemEnrichmentSummary{}
	}
	m := view.Metadata
	metadata := contentapi.EnrichmentMetadata{}
	if m.Title != "" {
		metadata.Title = contentapi.NewOptNilString(m.Title)
	}
	if m.Description != "" {
		metadata.Description = contentapi.NewOptNilString(m.Description)
	}
	if m.SiteName != "" {
		metadata.SiteName = contentapi.NewOptNilString(m.SiteName)
	}
	if m.Author != "" {
		metadata.Author = contentapi.NewOptNilString(m.Author)
	}
	if m.ImageURL != "" {
		metadata.ImageURL = contentapi.NewOptNilString(m.ImageURL)
	}
	if m.FaviconURL != "" {
		metadata.FaviconURL = contentapi.NewOptNilString(m.FaviconURL)
	}
	if m.CanonicalURL != "" {
		metadata.CanonicalURL = contentapi.NewOptNilString(m.CanonicalURL)
	}
	if !m.PublishedAt.IsZero() {
		metadata.PublishedAt = contentapi.NewOptNilDateTime(m.PublishedAt)
	}
	return contentapi.NewOptNilItemEnrichmentSummary(contentapi.ItemEnrichmentSummary{
		RunID:      contentapi.ItemID(view.RunID),
		Generation: view.Generation,
		ResultID:   contentapi.ItemID(view.ResultID),
		Metadata:   metadata,
		Coverage: contentapi.EnrichmentCoverage{
			MetadataAvailable: view.Coverage.MetadataAvailable,
			BodyAvailable:     view.Coverage.BodyAvailable,
			TextTruncated:     view.Coverage.TextTruncated,
		},
		Limitations:      toAPILimitations(view.Limitations),
		ExtractorVersion: view.ExtractorVersion,
		ProcessedAt:      view.ProcessedAt,
	})
}

func toAPIDetail(detail usecase.ItemDetail) (contentapi.Item, error) {
	result, err := toAPIItem(detail.Item)
	if err != nil {
		return contentapi.Item{}, err
	}
	result.Processing = toAPIProcessing(detail.Processing)
	if summary, ok := toAPIEnrichment(detail.Enrichment).Get(); ok {
		enrichment := contentapi.ItemEnrichment{
			RunID:            summary.RunID,
			Generation:       summary.Generation,
			ResultID:         summary.ResultID,
			Metadata:         summary.Metadata,
			Coverage:         summary.Coverage,
			Limitations:      summary.Limitations,
			ExtractorVersion: summary.ExtractorVersion,
			ProcessedAt:      summary.ProcessedAt,
			PlainText:        contentapi.NilString{Null: true},
		}
		if detail.PlainText != "" {
			enrichment.PlainText = contentapi.NewNilString(detail.PlainText)
		}
		result.Enrichment = contentapi.NewOptNilItemEnrichment(enrichment)
	}
	return result, nil
}
