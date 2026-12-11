package domain_test

import (
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
)

func TestEnrichmentSnapshotOriginAndOwnership(t *testing.T) {
	t.Parallel()
	result := readyProcessingResult()
	result.Limitations = []domain.ProcessingLimitation{domain.LimitationParserError}
	itemID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	runID := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	resultID := uuid.MustParse("00000000-0000-0000-0000-000000000003")
	now := time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC)
	snapshot, err := domain.NewEnrichmentSnapshot(itemID, runID, 2, resultID, result, now)
	if err != nil {
		t.Fatal(err)
	}
	result.Limitations[0] = domain.LimitationBodyRejected
	if snapshot.ItemID != itemID || snapshot.RunID != runID || snapshot.Generation != 2 ||
		snapshot.ResultID != resultID ||
		!snapshot.ProcessedAt.Equal(now) ||
		snapshot.Result.Limitations[0] != domain.LimitationParserError {
		t.Fatal("snapshot lost its origin or shares the input limitations")
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEnrichmentSnapshotRejectsInvalidOrigin(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(*domain.EnrichmentSnapshot)
	}{
		{
			name:   "missing item",
			change: func(s *domain.EnrichmentSnapshot) { s.ItemID = uuid.Nil() },
		},
		{
			name:   "missing run",
			change: func(s *domain.EnrichmentSnapshot) { s.RunID = uuid.Nil() },
		},
		{
			name:   "missing result",
			change: func(s *domain.EnrichmentSnapshot) { s.ResultID = uuid.Nil() },
		},
		{
			name:   "zero generation",
			change: func(s *domain.EnrichmentSnapshot) { s.Generation = 0 },
		},
		{
			name:   "negative generation",
			change: func(s *domain.EnrichmentSnapshot) { s.Generation = -1 },
		},
		{
			name:   "missing timestamp",
			change: func(s *domain.EnrichmentSnapshot) { s.ProcessedAt = time.Time{} },
		},
		{
			name:   "failed is not a snapshot",
			change: func(s *domain.EnrichmentSnapshot) { s.Result = failedProcessingResult() },
		},
		{
			name:   "invalid payload",
			change: func(s *domain.EnrichmentSnapshot) { s.Result.PlainText = "\x00" },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			id := uuid.MustParse("00000000-0000-0000-0000-000000000001")
			s := domain.EnrichmentSnapshot{
				ItemID:      id,
				RunID:       id,
				ResultID:    id,
				Generation:  1,
				Result:      readyProcessingResult(),
				ProcessedAt: time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC),
			}
			tt.change(&s)
			_, err := domain.NewEnrichmentSnapshot(s.ItemID, s.RunID, s.Generation, s.ResultID, s.Result, s.ProcessedAt)
			if !errors.Is(err, domain.ErrInvalidSnapshot) {
				t.Fatalf("constructor error = %v; want ErrInvalidSnapshot", err)
			}
		})
	}
}
