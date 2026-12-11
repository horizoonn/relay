package domain_test

import (
	"errors"
	"testing"

	"github.com/horizoonn/relay/content/internal/domain"
)

func TestDecideSnapshot(t *testing.T) {
	t.Parallel()
	metadata := domain.EnrichmentCoverage{MetadataAvailable: true}
	body := domain.EnrichmentCoverage{BodyAvailable: true}
	full := domain.EnrichmentCoverage{
		MetadataAvailable: true,
		BodyAvailable:     true,
	}
	truncated := domain.EnrichmentCoverage{
		MetadataAvailable: true,
		BodyAvailable:     true,
		TextTruncated:     true,
	}
	for _, tt := range []struct {
		name     string
		outcome  domain.ProcessingOutcome
		incoming domain.EnrichmentCoverage
		previous *domain.EnrichmentCoverage
		want     domain.SnapshotDecision
	}{
		{
			name:     "first failure leaves snapshot absent",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{},
			previous: nil,
			want:     domain.SnapshotNone,
		},
		{
			name:     "failed retry keeps metadata",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{},
			previous: &metadata,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "failed retry keeps full snapshot",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{},
			previous: &full,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "failed retry keeps truncated snapshot",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{},
			previous: &truncated,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "first metadata is useful",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: nil,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "first body without metadata is useful",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: body,
			previous: nil,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "first full snapshot is accepted",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: full,
			previous: nil,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "first truncated body is useful",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncated,
			previous: nil,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "metadata can replace metadata",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &metadata,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "full result improves metadata",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: full,
			previous: &metadata,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "truncated body improves metadata",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncated,
			previous: &metadata,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "metadata cannot replace full body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &full,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "metadata cannot replace body without metadata",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &body,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "metadata cannot replace truncated body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &truncated,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "truncated result cannot replace full body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncated,
			previous: &full,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "truncated result cannot replace body without metadata",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncated,
			previous: &body,
			want:     domain.SnapshotRetained,
		},
		{
			name:     "full result replaces truncated body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: full,
			previous: &truncated,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "truncated result can replace truncated body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncated,
			previous: &truncated,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "new full result can replace full result",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: full,
			previous: &full,
			want:     domain.SnapshotAccepted,
		},
		{
			name:     "body can replace full snapshot without field merging",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: body,
			previous: &full,
			want:     domain.SnapshotAccepted,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.DecideSnapshot(tt.outcome, tt.incoming, tt.previous)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("DecideSnapshot() = %q; want %q", got, tt.want)
			}
		})
	}
}

func TestDecideSnapshotRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	metadata := domain.EnrichmentCoverage{MetadataAvailable: true}
	empty := domain.EnrichmentCoverage{}
	truncatedWithoutBody := domain.EnrichmentCoverage{
		MetadataAvailable: true,
		TextTruncated:     true,
	}
	for _, tt := range []struct {
		name     string
		outcome  domain.ProcessingOutcome
		incoming domain.EnrichmentCoverage
		previous *domain.EnrichmentCoverage
	}{
		{
			name:     "missing outcome",
			outcome:  "",
			incoming: metadata,
			previous: nil,
		},
		{
			name:     "pending is not an outcome",
			outcome:  "pending",
			incoming: metadata,
			previous: nil,
		},
		{
			name:     "processing is not an outcome",
			outcome:  "processing",
			incoming: metadata,
			previous: nil,
		},
		{
			name:     "unknown outcome",
			outcome:  "partial",
			incoming: metadata,
			previous: nil,
		},
		{
			name:     "ready without useful data",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: empty,
			previous: nil,
		},
		{
			name:     "ready without useful data cannot hide behind old snapshot",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: empty,
			previous: &metadata,
		},
		{
			name:     "ready truncation without body",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: truncatedWithoutBody,
			previous: nil,
		},
		{
			name:     "failed with metadata",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: metadata,
			previous: nil,
		},
		{
			name:     "failed with body",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{BodyAvailable: true},
			previous: nil,
		},
		{
			name:     "failed with truncation",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: domain.EnrichmentCoverage{TextTruncated: true},
			previous: nil,
		},
		{
			name:     "empty previous is not an absent snapshot",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &empty,
		},
		{
			name:     "inconsistent previous snapshot",
			outcome:  domain.ProcessingOutcomeReady,
			incoming: metadata,
			previous: &truncatedWithoutBody,
		},
		{
			name:     "failed cannot retain empty previous snapshot",
			outcome:  domain.ProcessingOutcomeFailed,
			incoming: empty,
			previous: &empty,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.DecideSnapshot(tt.outcome, tt.incoming, tt.previous)
			if !errors.Is(err, domain.ErrInvalidSnapshot) {
				t.Fatalf("DecideSnapshot() error = %v; want ErrInvalidSnapshot", err)
			}
			if got != "" {
				t.Fatalf("invalid input returned snapshot decision %q", got)
			}
		})
	}
}
