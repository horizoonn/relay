package domain

import (
	"time"
	"uuid"
)

const RefreshReuseWindow = 10 * time.Second

type RefreshDecision string

const (
	RefreshRotate   RefreshDecision = "rotate"
	RefreshConflict RefreshDecision = "conflict"
	RefreshRevoke   RefreshDecision = "revoke"
)

type RefreshCredential struct {
	TokenHash  [32]byte
	SessionID  uuid.UUID
	Generation int64
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     *time.Time
}

func (c RefreshCredential) Validate() error {
	if c.TokenHash == [32]byte{} || c.SessionID == uuid.Nil() || c.Generation < 0 ||
		c.CreatedAt.IsZero() || !c.ExpiresAt.After(c.CreatedAt) ||
		(c.UsedAt != nil && (c.UsedAt.Before(c.CreatedAt) || !c.UsedAt.Before(c.ExpiresAt))) {
		return ErrInvalidRefreshCredential
	}
	return nil
}

func (s Session) DecideRefresh(c RefreshCredential, now time.Time) (RefreshDecision, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	if err := c.Validate(); err != nil {
		return "", err
	}
	if c.SessionID != s.ID || c.CreatedAt.Before(s.CreatedAt) || c.ExpiresAt.After(s.ExpiresAt) ||
		!s.Active(now) || now.Before(c.CreatedAt) || !now.Before(c.ExpiresAt) ||
		(c.UsedAt != nil && now.Before(*c.UsedAt)) {
		return "", ErrInvalidRefreshCredential
	}
	if c.UsedAt == nil {
		return RefreshRotate, nil
	}
	if now.Sub(*c.UsedAt) <= RefreshReuseWindow {
		return RefreshConflict, nil
	}
	return RefreshRevoke, nil
}
