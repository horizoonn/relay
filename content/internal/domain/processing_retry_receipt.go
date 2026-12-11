package domain

import (
	"crypto/sha256"
	"uuid"
)

type ProcessingRetryOutcome string

const (
	ProcessingRetryStarted   ProcessingRetryOutcome = "started"
	ProcessingRetryCoalesced ProcessingRetryOutcome = "coalesced"
)

type ProcessingRetryReceipt struct {
	ItemID             uuid.UUID
	FingerprintVersion int16
	Fingerprint        [sha256.Size]byte
	RunID              uuid.UUID
	Generation         int64
	Outcome            ProcessingRetryOutcome
}
