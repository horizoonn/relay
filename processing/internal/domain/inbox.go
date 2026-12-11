package domain

import (
	"errors"
	"time"
	"uuid"
)

type EventType string

const (
	EventProcessingRequested EventType = "content.processing.requested.v1"
	EventItemDeleted         EventType = "content.item.deleted.v1"
)

var (
	ErrInvalidReceipt  = errors.New("invalid processing inbox receipt")
	ErrReceiptConflict = errors.New("processing event identity conflict")
)

type InboxReceipt struct {
	EventID           uuid.UUID
	EventType         EventType
	ItemID            uuid.UUID
	ItemVersion       int64
	RunID             uuid.UUID
	Generation        int64
	DeletedGeneration int64
	ReceivedAt        time.Time
}

func (r InboxReceipt) Validate() error {
	if r.EventID == uuid.Nil() || r.ItemID == uuid.Nil() || r.ItemVersion <= 0 || !validRunTime(r.ReceivedAt) {
		return ErrInvalidReceipt
	}
	switch r.EventType {
	case EventProcessingRequested:
		if r.RunID == uuid.Nil() || r.Generation <= 0 || r.DeletedGeneration != 0 {
			return ErrInvalidReceipt
		}
	case EventItemDeleted:
		if r.RunID != uuid.Nil() || r.Generation != 0 || r.DeletedGeneration <= 0 {
			return ErrInvalidReceipt
		}
	default:
		return ErrInvalidReceipt
	}
	return nil
}
