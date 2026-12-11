package cursor

import (
	"errors"
	"strings"
	"testing"
)

func TestCodecRoundTripAndValidation(t *testing.T) {
	t.Parallel()
	if _, err := NewCodec([]byte("short"), 0); err == nil {
		t.Fatal("expected short key error")
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	codec, err := NewCodec(key, 512)
	if err != nil {
		t.Fatal(err)
	}
	type sample struct {
		V int    `json:"v"`
		S string `json:"s"`
	}
	token, err := codec.Encode(sample{V: 1, S: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	var got sample
	if decodeErr := codec.Decode(token, &got); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if got != (sample{V: 1, S: "hello"}) {
		t.Fatalf("unexpected decoded value: %+v", got)
	}
	for _, bad := range []string{"", token + "x", strings.Repeat("a", 513), "not-valid!!!"} {
		if decodeErr := codec.Decode(bad, &got); !errors.Is(decodeErr, ErrInvalid) {
			t.Fatalf("expected ErrInvalid for %q, got %v", bad, decodeErr)
		}
	}
	other, err := NewCodec([]byte("fedcba9876543210fedcba9876543210"), 512)
	if err != nil {
		t.Fatal(err)
	}
	if decodeErr := other.Decode(token, &got); !errors.Is(decodeErr, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for wrong key, got %v", decodeErr)
	}
}
