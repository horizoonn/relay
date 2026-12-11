package htmlparser

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

func BenchmarkHasContentFilteredNavigation(b *testing.B) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader("<nav>" + strings.Repeat("<p>Navigation link</p>", 1000) + "</nav>"))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if hasContent(doc) {
			b.Fatal("navigation counted as content")
		}
	}
}
