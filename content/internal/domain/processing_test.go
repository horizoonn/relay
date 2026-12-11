package domain_test

import (
	"errors"
	"testing"

	"github.com/horizoonn/relay/content/internal/domain"
)

func TestProcessingRetryDecision(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		state       domain.ProcessingState
		limitations []domain.ProcessingLimitation
		want        domain.ProcessingRetryDecision
	}{
		{
			name:        "pending uses current run",
			state:       domain.ProcessingPending,
			limitations: nil,
			want:        domain.ProcessingRetryCoalesce,
		},
		{
			name:        "processing uses current run",
			state:       domain.ProcessingInProgress,
			limitations: nil,
			want:        domain.ProcessingRetryCoalesce,
		},
		{
			name:        "failed starts new run",
			state:       domain.ProcessingFailed,
			limitations: nil,
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "failed with limitation starts new run",
			state:       domain.ProcessingFailed,
			limitations: []domain.ProcessingLimitation{domain.LimitationParserError},
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "ready without limitations rejects refresh",
			state:       domain.ProcessingReady,
			limitations: nil,
			want:        domain.ProcessingRetryReject,
		},
		{
			name:        "ready with empty limitations rejects refresh",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{},
			want:        domain.ProcessingRetryReject,
		},
		{
			name:        "ready after parser timeout allows retry",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{domain.LimitationParserTimeout},
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "ready after parser error allows retry",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{domain.LimitationParserError},
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "ready with rejected body allows retry",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{domain.LimitationBodyRejected},
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "ready with truncated text allows retry",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{domain.LimitationTextTruncated},
			want:        domain.ProcessingRetryStart,
		},
		{
			name:        "ready with multiple limitations allows retry",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{domain.LimitationParserError, domain.LimitationBodyRejected},
			want:        domain.ProcessingRetryStart,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.state.RetryDecision(tt.limitations)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("RetryDecision() = %q; want %q", got, tt.want)
			}
		})
	}
}

func TestProcessingRetryDecisionRejectsInvalidState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		state       domain.ProcessingState
		limitations []domain.ProcessingLimitation
	}{
		{
			name:        "missing state",
			state:       "",
			limitations: nil,
		},
		{
			name:        "unknown state",
			state:       "partial",
			limitations: nil,
		},
		{
			name:        "unknown ready limitation",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{"unknown"},
		},
		{
			name:        "unknown failed limitation",
			state:       domain.ProcessingFailed,
			limitations: []domain.ProcessingLimitation{"unknown"},
		},
		{
			name:        "empty limitation",
			state:       domain.ProcessingReady,
			limitations: []domain.ProcessingLimitation{""},
		},
		{
			name:        "pending with terminal limitation",
			state:       domain.ProcessingPending,
			limitations: []domain.ProcessingLimitation{domain.LimitationParserTimeout},
		},
		{
			name:        "processing with terminal limitation",
			state:       domain.ProcessingInProgress,
			limitations: []domain.ProcessingLimitation{domain.LimitationBodyRejected},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.state.RetryDecision(tt.limitations)
			if !errors.Is(err, domain.ErrInvalidProcessingState) {
				t.Fatalf("RetryDecision() error = %v; want ErrInvalidProcessingState", err)
			}
			if got != "" {
				t.Fatalf("invalid state returned retry decision %q", got)
			}
		})
	}
}
