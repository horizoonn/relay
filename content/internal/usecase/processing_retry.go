package usecase

import (
	"crypto/sha256"
	"time"
	"uuid"
)

type ProcessingRetryClaim struct {
	OwnerID            uuid.UUID
	Key                string
	ItemID             uuid.UUID
	FingerprintVersion int16
	Fingerprint        [sha256.Size]byte
	Now                time.Time
}
