package htmlparser

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMetadataNormalization(t *testing.T) {
	t.Parallel()
	if got := cleanText("\x00 Hello \n\t world\x01 ", 0, 0); got != "Hello world" {
		t.Fatalf("got %q", got)
	}
	if got := cleanText("Яяю", 0, 2); got != "Яя" {
		t.Fatalf("rune limit: %q", got)
	}
	for _, limit := range []int{1, 2, 3, 4, 5} {
		value, truncated := truncateUTF8("Яяю", limit)
		if !truncated || !utf8.ValidString(value) || len(value) > limit {
			t.Fatalf("UTF-8 limit %d: %q", limit, value)
		}
	}
	base, err := url.Parse(fixtureURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"javascript:alert(1)",
		"data:image/png;base64,test",
		"https://user:secret@example.com/a",
		"https://example.com/\x00",
		strings.Repeat("a", 4097),
	} {
		if got := metadataURL(base, raw); got != "" {
			t.Fatalf("invalid URL accepted: %q", got)
		}
	}
	if got := metadataURL(base, "//cdn.example.com/image.jpg"); got != "https://cdn.example.com/image.jpg" {
		t.Fatalf("relative URL: %q", got)
	}
}
