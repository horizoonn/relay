package domain

import (
	"fmt"
	"slices"
	"time"
	"uuid"
)

type EnrichmentSnapshot struct {
	ItemID      uuid.UUID
	RunID       uuid.UUID
	Generation  int64
	ResultID    uuid.UUID
	Result      ProcessingResult
	ProcessedAt time.Time
}

func NewEnrichmentSnapshot(
	itemID, runID uuid.UUID,
	generation int64,
	resultID uuid.UUID,
	result ProcessingResult,
	now time.Time,
) (EnrichmentSnapshot, error) {
	snapshot := EnrichmentSnapshot{
		ItemID:      itemID,
		RunID:       runID,
		Generation:  generation,
		ResultID:    resultID,
		Result:      result,
		ProcessedAt: now,
	}
	if err := snapshot.Validate(); err != nil {
		return EnrichmentSnapshot{}, err
	}
	snapshot.Result.Limitations = slices.Clone(result.Limitations)
	return snapshot, nil
}

func (s EnrichmentSnapshot) Validate() error {
	if s.ItemID == uuid.Nil() || s.RunID == uuid.Nil() || s.ResultID == uuid.Nil() ||
		s.Generation <= 0 || s.ProcessedAt.IsZero() || s.Result.Outcome != ProcessingOutcomeReady {
		return fmt.Errorf("%w: invalid origin or outcome", ErrInvalidSnapshot)
	}
	if err := s.Result.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	return nil
}
