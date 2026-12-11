package identityv1

import (
	"fmt"
	"time"
	"uuid"

	platformcursor "github.com/horizoonn/relay/platform/pkg/cursor"

	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

const sessionCursorVersion = 1

type CursorCodec struct {
	codec *platformcursor.Codec
}

type cursorPayload struct {
	Version   int       `json:"v"`
	Owner     uuid.UUID `json:"o"`
	CreatedAt time.Time `json:"t"`
	ID        uuid.UUID `json:"i"`
}

func NewCursorCodec(key []byte) (*CursorCodec, error) {
	codec, err := platformcursor.NewCodec(key, platformcursor.DefaultMaxLength)
	if err != nil {
		return nil, fmt.Errorf("initialize session cursor codec: %w", err)
	}
	return &CursorCodec{
		codec: codec,
	}, nil
}

func (c *CursorCodec) Encode(owner uuid.UUID, anchor session.Anchor) (string, error) {
	token, err := c.codec.Encode(cursorPayload{
		Version:   sessionCursorVersion,
		Owner:     owner,
		CreatedAt: anchor.CreatedAt,
		ID:        anchor.ID,
	})
	if err != nil {
		return "", fmt.Errorf("encode session cursor: %w", err)
	}
	return token, nil
}

func (c *CursorCodec) Decode(raw string, owner uuid.UUID) (*session.Anchor, error) {
	var payload cursorPayload
	if err := c.codec.Decode(raw, &payload); err != nil ||
		payload.Version != sessionCursorVersion ||
		payload.Owner != owner ||
		payload.CreatedAt.IsZero() || payload.ID == uuid.Nil() {
		return nil, session.ErrInvalidQuery
	}
	return &session.Anchor{
		CreatedAt: payload.CreatedAt,
		ID:        payload.ID,
	}, nil
}
