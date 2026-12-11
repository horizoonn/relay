package accessjwt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

type Verifier struct {
	keys map[string]ed25519.PublicKey
	now  func() time.Time
}

func NewVerifier(keys map[string]ed25519.PublicKey) (*Verifier, error) {
	if len(keys) == 0 {
		return nil, errors.New("no Relay access verification keys")
	}
	copyKeys := make(map[string]ed25519.PublicKey, len(keys))
	for keyID, public := range keys {
		if !validKeyID(keyID) || len(public) != ed25519.PublicKeySize {
			return nil, errors.New("invalid Relay access verification key")
		}
		copyKeys[keyID] = bytes.Clone(public)
	}
	return &Verifier{
		keys: copyKeys,
		now:  time.Now,
	}, nil
}

func (v *Verifier) Verify(raw string) (Access, error) {
	if v == nil || v.now == nil || len(v.keys) == 0 || raw == "" || len(raw) > maxTokenBytes {
		return Access{}, ErrInvalidToken
	}

	data := new(claims)
	token, err := jwt.ParseWithClaims(
		raw,
		data,
		v.verificationKey,
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(issuerName),
		jwt.WithAudience(audienceName),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(v.now),
		jwt.WithStrictDecoding(),
	)
	if err != nil || !token.Valid {
		return Access{}, ErrInvalidToken
	}
	if err = validateClaims(data, v.now().UTC()); err != nil {
		return Access{}, ErrInvalidToken
	}
	return accessFromClaims(data)
}

func (v *Verifier) verificationKey(token *jwt.Token) (any, error) {
	if token.Method.Alg() != jwt.SigningMethodEdDSA.Alg() || token.Header["typ"] != tokenType {
		return nil, ErrInvalidToken
	}
	keyID, ok := token.Header["kid"].(string)
	if !ok {
		return nil, ErrInvalidToken
	}
	public, ok := v.keys[keyID]
	if !ok {
		return nil, ErrInvalidToken
	}
	return public, nil
}

func validateClaims(data *claims, now time.Time) error {
	if data.IssuedAt == nil ||
		data.ExpiresAt == nil ||
		len(data.Audience) != 1 ||
		data.Audience[0] != audienceName {
		return ErrInvalidToken
	}
	if data.IssuedAt.After(now.Add(maxFutureIAT)) ||
		!data.ExpiresAt.After(data.IssuedAt.Time) ||
		data.ExpiresAt.Sub(data.IssuedAt.Time) > maxLifetime {
		return ErrInvalidToken
	}
	return nil
}

func accessFromClaims(data *claims) (Access, error) {
	userID, err := uuid.Parse(data.Subject)
	if err != nil || userID == uuid.Nil() {
		return Access{}, ErrInvalidToken
	}
	sessionID, err := uuid.Parse(data.SessionID)
	if err != nil || sessionID == uuid.Nil() {
		return Access{}, ErrInvalidToken
	}
	decodedHash, err := base64.RawURLEncoding.DecodeString(data.CSRFHash)
	if err != nil || len(decodedHash) != 32 ||
		base64.RawURLEncoding.EncodeToString(decodedHash) != data.CSRFHash {
		return Access{}, ErrInvalidToken
	}
	var csrfHash [32]byte
	copy(csrfHash[:], decodedHash)
	return Access{
		UserID:    userID,
		SessionID: sessionID,
		CSRFHash:  csrfHash,
		ExpiresAt: data.ExpiresAt.Time,
	}, nil
}
