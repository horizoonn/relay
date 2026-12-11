package email

import (
	"encoding/json/v2"
	"time"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/secret"
)

const (
	passwordChangedMail         = "password_changed"
	passwordChangedMailLifetime = 24 * time.Hour
)

type mailPayload struct {
	Email   string
	Purpose string
	Token   string
}

func (d *Delivery) decodePayload(encrypted []byte) (mailPayload, [32]byte, error) {
	plain, err := d.cipher.Open(encrypted)
	if err != nil {
		return mailPayload{}, [32]byte{}, ErrInvalidMailJob
	}
	var payload mailPayload
	if json.Unmarshal(plain, &payload) != nil ||
		(domain.AccountTokenPurpose(payload.Purpose).Lifetime() == 0 &&
			payload.Purpose != passwordChangedMail) {
		return mailPayload{}, [32]byte{}, ErrInvalidMailJob
	}
	normalized, err := domain.NormalizeEmail(payload.Email)
	if err != nil || normalized != payload.Email {
		return mailPayload{}, [32]byte{}, ErrInvalidMailJob
	}
	if payload.Purpose == passwordChangedMail {
		if payload.Token != "" {
			return mailPayload{}, [32]byte{}, ErrInvalidMailJob
		}
		return payload, [32]byte{}, nil
	}
	hash, err := secret.Digest(payload.Token)
	if err != nil {
		return mailPayload{}, [32]byte{}, ErrInvalidMailJob
	}
	return payload, hash, nil
}
