package parserprocess

import (
	"bytes"
	"errors"
	"testing"
)

func TestStreamCaps(t *testing.T) {
	t.Parallel()
	for _, retain := range []bool{false, true} {
		cancelled := false
		sink := limitedOutput{
			limit:  16,
			retain: retain,
			stop:   func() { cancelled = true },
		}
		data := bytes.Repeat([]byte("x"), 16)
		if n, err := sink.Write(data); err != nil || n != len(data) {
			t.Fatalf("at limit: %d, %v", n, err)
		}
		if cancelled {
			t.Fatal("cancelled at exact limit")
		}
		if !retain && sink.data.Len() != 0 {
			t.Fatal("diagnostics retained")
		}
		if _, err := sink.Write([]byte("x")); !errors.Is(err, ErrOutputTooLarge) {
			t.Fatal(err)
		}
		if !cancelled || !sink.exceeded || sink.data.Len() > sink.limit {
			t.Fatal("overflow did not cancel within memory cap")
		}
	}
}
