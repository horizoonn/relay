package deliveryv1

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

func TestInboxCursorBindsOwnerClientAndAnchor(t *testing.T) {
	t.Parallel()
	codec, err := newCursorCodec(strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	ownerID, clientID := uuid.New(), uuid.New()
	expected := delivery.Cursor{
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
		ID:        uuid.New(),
	}
	token, err := codec.encode(ownerID, clientID, expected)
	if err != nil || len(token) > maxInboxCursorLength {
		t.Fatalf("encode signed cursor: %v", err)
	}
	actual, err := codec.decode(token, ownerID, clientID)
	if err != nil || actual != expected {
		t.Fatalf("decode signed cursor: %+v (%v)", actual, err)
	}
	signed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	signed[0] ^= 1
	tampered := base64.RawURLEncoding.EncodeToString(signed)
	const unsignedCursor = `{"CreatedAt":"2026-11-29T12:00:00Z","ID":"7c41a321-56ca-4d99-9c0f-2c1d7461613f"}`
	unsignedToken := base64.RawURLEncoding.EncodeToString([]byte(unsignedCursor))

	cases := []struct {
		name, token       string
		ownerID, clientID uuid.UUID
	}{
		{
			name:     "another owner",
			token:    token,
			ownerID:  uuid.New(),
			clientID: clientID,
		},
		{
			name:     "another client",
			token:    token,
			ownerID:  ownerID,
			clientID: uuid.New(),
		},
		{
			name:     "tampered",
			token:    tampered,
			ownerID:  ownerID,
			clientID: clientID,
		},
		{
			name:     "unsigned",
			token:    unsignedToken,
			ownerID:  ownerID,
			clientID: clientID,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, decodeErr := codec.decode(tc.token, tc.ownerID, tc.clientID); !errors.Is(decodeErr, domain.ErrInvalid) {
				t.Fatalf("expected invalid cursor, got %v", decodeErr)
			}
		})
	}
}
