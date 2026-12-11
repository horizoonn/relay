package cursor

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
)

var ErrInvalid = errors.New("invalid cursor")

const DefaultMaxLength = 2048

type Codec struct {
	key       []byte
	maxLength int
}

func NewCodec(key []byte, maxLength int) (*Codec, error) {
	if len(key) < 32 {
		return nil, errors.New("cursor signing key must contain at least 32 bytes")
	}
	if maxLength <= 0 {
		maxLength = DefaultMaxLength
	}
	return &Codec{
		key:       append([]byte(nil), key...),
		maxLength: maxLength,
	}, nil
}

func (c *Codec) Encode(payload any) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(append(data, c.sign(data)...)), nil
}

func (c *Codec) Decode(token string, dst any) error {
	if token == "" || len(token) > c.maxLength {
		return ErrInvalid
	}
	buf, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(buf) <= sha256.Size {
		return ErrInvalid
	}
	data, signature := buf[:len(buf)-sha256.Size], buf[len(buf)-sha256.Size:]
	if !hmac.Equal(signature, c.sign(data)) {
		return ErrInvalid
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return ErrInvalid
	}
	return nil
}

func (c *Codec) sign(data []byte) []byte {
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}
