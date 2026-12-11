package deliveryv1

import (
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/cursor"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

const (
	inboxCursorVersion   = 1
	maxInboxCursorLength = 512
)

type cursorCodec struct {
	codec *cursor.Codec
}

type inboxCursor struct {
	Version   int       `json:"v"`
	Owner     uuid.UUID `json:"o"`
	Client    uuid.UUID `json:"c"`
	CreatedAt time.Time `json:"t"`
	ID        uuid.UUID `json:"i"`
}

func newCursorCodec(key string) (cursorCodec, error) {
	codec, err := cursor.NewCodec([]byte(key), maxInboxCursorLength)
	if err != nil {
		return cursorCodec{}, err
	}
	return cursorCodec{codec: codec}, nil
}

func (c cursorCodec) encode(ownerID, clientID uuid.UUID, after delivery.Cursor) (string, error) {
	return c.codec.Encode(inboxCursor{
		Version:   inboxCursorVersion,
		Owner:     ownerID,
		Client:    clientID,
		CreatedAt: after.CreatedAt,
		ID:        after.ID,
	})
}

func (c cursorCodec) decode(token string, ownerID, clientID uuid.UUID) (delivery.Cursor, error) {
	var parsed inboxCursor
	if err := c.codec.Decode(token, &parsed); err != nil || parsed.Version != inboxCursorVersion ||
		parsed.Owner != ownerID || parsed.Client != clientID || parsed.ID == uuid.Nil() || parsed.CreatedAt.IsZero() {
		return delivery.Cursor{}, domain.ErrInvalid
	}
	return delivery.Cursor{
		CreatedAt: parsed.CreatedAt,
		ID:        parsed.ID,
	}, nil
}
