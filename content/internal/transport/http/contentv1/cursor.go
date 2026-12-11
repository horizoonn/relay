package contentv1

import (
	"crypto/sha256"
	"time"
	"uuid"

	platformcursor "github.com/horizoonn/relay/platform/pkg/cursor"

	"github.com/horizoonn/relay/content/internal/usecase/collection"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

var ErrInvalidCursor = platformcursor.ErrInvalid

const (
	cursorVersion       = 1
	searchCursorVersion = 2
	maxCursorLength     = 2048
)

type CursorCodec struct {
	codec *platformcursor.Codec
}

func NewCursorCodec(key []byte) (*CursorCodec, error) {
	codec, err := platformcursor.NewCodec(key, maxCursorLength)
	if err != nil {
		return nil, err
	}
	return &CursorCodec{codec: codec}, nil
}

type cursorPayload struct {
	Version int              `json:"v"`
	Owner   uuid.UUID        `json:"o"`
	Surface string           `json:"s"`
	Query   [32]byte         `json:"q"`
	At      time.Time        `json:"t"`
	ID      uuid.UUID        `json:"i"`
	Tier    search.MatchTier `json:"r,omitempty"`
}

func (c *CursorCodec) EncodeCollection(
	owner uuid.UUID,
	surface string,
	anchor collection.Anchor,
) (string, error) {
	return c.encode(cursorPayload{
		Version: cursorVersion,
		Owner:   owner,
		Surface: surface,
		At:      anchor.At.UTC(),
		ID:      anchor.ID,
	})
}

func (c *CursorCodec) DecodeCollection(
	value string,
	owner uuid.UUID,
	surface string,
) (collection.Anchor, error) {
	p, err := c.decode(value)
	if err != nil || p.Version != cursorVersion || p.Owner != owner ||
		p.Surface != surface || p.Tier != 0 || p.Query != ([32]byte{}) {
		return collection.Anchor{}, ErrInvalidCursor
	}
	return collection.Anchor{
		At: p.At,
		ID: p.ID,
	}, nil
}

func (c *CursorCodec) EncodeSearch(
	owner uuid.UUID,
	query string,
	anchor search.Anchor,
) (string, error) {
	return c.encode(cursorPayload{
		Version: searchCursorVersion,
		Owner:   owner,
		Surface: "search",
		Query:   sha256.Sum256([]byte(query)),
		At:      anchor.LastCapturedAt.UTC(),
		ID:      anchor.ID,
		Tier:    anchor.Tier,
	})
}

func (c *CursorCodec) DecodeSearch(
	value string,
	owner uuid.UUID,
	query string,
) (search.Anchor, error) {
	p, err := c.decode(value)
	if err != nil || p.Version != searchCursorVersion || p.Owner != owner ||
		p.Surface != "search" || p.Query != sha256.Sum256([]byte(query)) {
		return search.Anchor{}, ErrInvalidCursor
	}
	return search.Anchor{
		Tier:           p.Tier,
		LastCapturedAt: p.At,
		ID:             p.ID,
	}, nil
}

func (c *CursorCodec) encode(p cursorPayload) (string, error) {
	return c.codec.Encode(p)
}

func (c *CursorCodec) decode(value string) (cursorPayload, error) {
	var p cursorPayload
	if err := c.codec.Decode(value, &p); err != nil {
		return cursorPayload{}, ErrInvalidCursor
	}
	if p.At.IsZero() || p.ID == uuid.Nil() {
		return cursorPayload{}, ErrInvalidCursor
	}
	p.At = p.At.UTC()
	return p, nil
}
