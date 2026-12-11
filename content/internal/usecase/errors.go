package usecase

import "errors"

var (
	ErrProcessingIntentNotFound   = errors.New("processing intent not found")
	ErrEnrichmentSnapshotNotFound = errors.New("enrichment snapshot not found")
)
