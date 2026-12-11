package domain

import (
	"errors"
	"time"
	"uuid"
)

var (
	ErrInvalid            = errors.New("invalid delivery request")
	ErrNotFound           = errors.New("delivery resource not found")
	ErrKeyConflict        = errors.New("idempotency key conflict")
	ErrClientLimit        = errors.New("active client limit reached")
	ErrTransition         = errors.New("invalid delivery transition")
	ErrContentUnavailable = errors.New("content unavailable")
	ErrQuarantineFull     = errors.New("delivery lifecycle quarantine capacity reached")
)

const ReceiptLifetime = 7 * 24 * time.Hour

type State string

const (
	Pending   State = "pending"
	Received  State = "received"
	Dismissed State = "dismissed"
	Cancelled State = "cancelled"
)

type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

type PendingSnapshot struct {
	LastInsertion uuid.UUID
	DeliveryID    uuid.UUID
}

type Client struct {
	ID           uuid.UUID
	Name         string
	RegisteredAt time.Time
}

type Delivery struct {
	ID        uuid.UUID
	ItemID    uuid.UUID
	State     State
	CreatedAt time.Time
}

func (d Delivery) Acknowledge() (State, error) {
	switch d.State {
	case Pending:
		return Received, nil
	case Received, Dismissed:
		return d.State, nil
	case Cancelled:
	}
	return "", ErrTransition
}

func (d Delivery) Dismiss() (State, error) {
	switch d.State {
	case Received, Dismissed:
		return Dismissed, nil
	case Pending, Cancelled:
	}
	return "", ErrTransition
}
