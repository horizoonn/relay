package accessjwt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

type Issuer struct {
	keyID   string
	private ed25519.PrivateKey
	now     func() time.Time
}

func NewIssuer(keyID string, private ed25519.PrivateKey) (*Issuer, error) {
	if !validKeyID(keyID) {
		return nil, errors.New("invalid signing key ID")
	}
	if len(private) != ed25519.PrivateKeySize ||
		!bytes.Equal(ed25519.NewKeyFromSeed(private[:ed25519.SeedSize]), private) {
		return nil, errors.New("invalid Ed25519 private key")
	}
	return &Issuer{
		keyID:   keyID,
		private: bytes.Clone(private),
		now:     time.Now,
	}, nil
}

func (i *Issuer) Issue(
	userID, sessionID uuid.UUID,
	csrfHash [32]byte,
	sessionExpiresAt time.Time,
) (Token, error) {
	if i == nil || i.now == nil || len(i.private) != ed25519.PrivateKeySize ||
		userID == uuid.Nil() || sessionID == uuid.Nil() || csrfHash == [32]byte{} {
		return Token{}, errors.New("invalid access token input")
	}

	now := i.now().UTC().Truncate(time.Second)
	expiresAt := now.Add(maxLifetime)
	if sessionExpiresAt.Before(expiresAt) {
		expiresAt = sessionExpiresAt
	}
	expiresAt = expiresAt.UTC().Truncate(time.Second)
	if !expiresAt.After(now) {
		return Token{}, errors.New("session has expired")
	}

	data := claims{
		Issuer:    issuerName,
		Subject:   userID.String(),
		Audience:  jwt.ClaimStrings{audienceName},
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(expiresAt),
		SessionID: sessionID.String(),
		CSRFHash:  base64.RawURLEncoding.EncodeToString(csrfHash[:]),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, data)
	token.Header["typ"] = tokenType
	token.Header["kid"] = i.keyID

	raw, err := token.SignedString(i.private)
	if err != nil {
		return Token{}, fmt.Errorf("sign Relay access token: %w", err)
	}
	return Token{
		Raw:       raw,
		ExpiresAt: expiresAt,
	}, nil
}
