package domain

import "fmt"

type EnrichmentCoverage struct {
	MetadataAvailable bool
	BodyAvailable     bool
	TextTruncated     bool
}

func (c EnrichmentCoverage) valid() bool {
	return (c.MetadataAvailable || c.BodyAvailable) && (!c.TextTruncated || c.BodyAvailable)
}

type SnapshotDecision string

const (
	SnapshotAccepted SnapshotDecision = "accepted"
	SnapshotRetained SnapshotDecision = "retained"
	SnapshotNone     SnapshotDecision = "none"
)

func DecideSnapshot(
	outcome ProcessingOutcome,
	incoming EnrichmentCoverage,
	previous *EnrichmentCoverage,
) (SnapshotDecision, error) {
	if previous != nil && !previous.valid() {
		return "", fmt.Errorf("%w: previous coverage is not useful or consistent", ErrInvalidSnapshot)
	}

	switch outcome {
	case ProcessingOutcomeFailed:
		if incoming != (EnrichmentCoverage{}) {
			return "", fmt.Errorf("%w: failed result has coverage", ErrInvalidSnapshot)
		}
		if previous != nil {
			return SnapshotRetained, nil
		}
		return SnapshotNone, nil
	case ProcessingOutcomeReady:
		if !incoming.valid() {
			return "", fmt.Errorf("%w: ready coverage is not useful or consistent", ErrInvalidSnapshot)
		}
	default:
		return "", fmt.Errorf("%w: unknown outcome", ErrInvalidSnapshot)
	}

	if previous != nil && previous.BodyAvailable {
		if !incoming.BodyAvailable || (incoming.TextTruncated && !previous.TextTruncated) {
			return SnapshotRetained, nil
		}
	}
	return SnapshotAccepted, nil
}
