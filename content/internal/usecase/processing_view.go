package usecase

import (
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
)

type ProcessingView struct {
	RunID       uuid.UUID
	Generation  int64
	State       domain.ProcessingState
	Outcome     domain.ProcessingOutcome
	Limitations []domain.ProcessingLimitation
	ErrorCode   domain.ProcessingErrorCode
}

type EnrichmentSummary struct {
	RunID            uuid.UUID
	Generation       int64
	ResultID         uuid.UUID
	Metadata         domain.EnrichmentMetadata
	Coverage         domain.EnrichmentCoverage
	Limitations      []domain.ProcessingLimitation
	ExtractorVersion string
	ProcessedAt      time.Time
}

type ItemDetail struct {
	domain.Item
	Processing *ProcessingView
	Enrichment *EnrichmentSummary
	PlainText  string
}
