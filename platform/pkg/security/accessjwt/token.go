package accessjwt

import (
	"errors"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuerName    = "relay-identity"
	audienceName  = "relay-api"
	tokenType     = "relay-at+jwt" //nolint:gosec // Public JWT type discriminator.
	maxLifetime   = 5 * time.Minute
	maxFutureIAT  = 30 * time.Second
	maxTokenBytes = 4096
)

var ErrInvalidToken = errors.New("invalid Relay access token")

type Access struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	CSRFHash  [32]byte
	ExpiresAt time.Time
}

type Token struct {
	Raw       string
	ExpiresAt time.Time
}

type claims struct {
	jwt.RegisteredClaims
	SessionID string `json:"sid"`
	CSRFHash  string `json:"csrf_hash"`
}
