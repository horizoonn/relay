package htmlparser

import (
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
)

func ldPage(script string) string {
	return `<html><head><title>Page</title><script type="application/ld+json">` + script + `</script></head><body></body></html>`
}

func TestJSONLDSelectsCurrentArticleOnly(t *testing.T) {
	t.Parallel()
	result := parseSource(t, ldPage(`{"@context":"https://do-not-fetch.example/context","@graph":[
 {"@type":"Person","name":"Unrelated person"},
 {"@type":"Article","url":"https://example.com/other","author":{"name":"Wrong author"}},
 {"@type":["CreativeWork","NewsArticle"],"mainEntityOfPage":{"@id":"https://example.com/articles/queue?utm=test"},"author":[{"name":"Alice"},{"name":"Борис"}],"datePublished":"2026-10-09T14:00:00+03:00","isRelatedTo":{"@type":"Article","author":{"name":"Nested author"}}}
 ]}`))
	if result.Metadata.Author != "Alice, Борис" || result.Metadata.PublishedAt.IsZero() {
		t.Fatalf("wrong article selected: %+v", result.Metadata)
	}
}

func TestJSONLDAmbiguousArticlesAreNotMerged(t *testing.T) {
	t.Parallel()
	for _, script := range []string{
		`[{"@type":"Article","author":{"name":"Alice"}},{"@type":"Article","author":{"name":"Bob"}}]`,
		`{"@type":"Article","url":"https://example.com/other","author":{"name":"Other author"}}`,
		`{"@type":"Product","author":{"name":"Seller"}}`,
		`{"@type":"Article","author":{"name":"Bad"}} {"@type":"Article"}`,
	} {
		result := parseSource(t, ldPage(script))
		if result.Metadata.Author != "" {
			t.Fatalf("ambiguous/unrelated author selected: %+v", result.Metadata)
		}
	}
}

func TestJSONLDBudgetsPreserveHTMLMetadata(t *testing.T) {
	t.Parallel()
	valid := `{"@type":"Article","author":{"name":"JSON Author"}}`
	nested := strings.Repeat(`{"nested":`, maxJSONLDDepth+1) + `null` + strings.Repeat("}", maxJSONLDDepth+1)
	manyNodes, err := json.Marshal(make([]int, maxJSONLDNodes))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, scripts string }{
		{
			name:    "count",
			scripts: strings.Repeat(`<script type="application/ld+json">`+valid+`</script>`, maxJSONLDScripts+1),
		},
		{
			name:    "bytes",
			scripts: `<script type="application/ld+json">` + valid + `</script><script type="application/ld+json">"` + strings.Repeat("a", maxJSONLDBytes) + `"</script>`,
		},
		{
			name:    "depth",
			scripts: `<script type="application/ld+json">` + valid + `</script><script type="application/ld+json">` + nested + `</script>`,
		},
		{
			name:    "nodes",
			scripts: `<script type="application/ld+json">` + valid + `</script><script type="application/ld+json">` + string(manyNodes) + `</script>`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseSource(t, `<title>HTML survives</title><meta name="author" content="HTML Author">`+tt.scripts)
			if result.Metadata.Title != "HTML survives" || result.Metadata.Author != "HTML Author" {
				t.Fatalf("budget bypass or HTML lost: %+v", result.Metadata)
			}
		})
	}
}

func TestMalformedJSONLDSkippedIndependently(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		`<title>Page</title><script type="application/ld+json">{broken</script><script type="application/ld+json">{"@type":"Article","author":{"name":"Valid Author"}}</script>`,
	)
	if result.Metadata.Author != "Valid Author" {
		t.Fatalf("valid later script lost: %+v", result.Metadata)
	}
}

func TestJSONLDBoundary(t *testing.T) {
	t.Parallel()
	for _, count := range []int{maxJSONLDScripts, maxJSONLDScripts + 1} {
		source := `<title>Page</title>` + strings.Repeat(`<script type="application/ld+json">{}</script>`, count-1) + `<script type="application/ld+json">{"@type":"Article","author":{"name":"Author"}}</script>`
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			result := parseSource(t, source)
			if count == maxJSONLDScripts && result.Metadata.Author != "Author" {
				t.Fatal("exact script budget rejected")
			}
			if count > maxJSONLDScripts && result.Metadata.Author != "" {
				t.Fatal("script budget bypassed")
			}
		})
	}
}

func TestJSONLDExplicitURLCannotBeOverriddenByFragmentID(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		ldPage(`{"@type":"Article","@id":"#article","url":"https://example.com/other","author":{"name":"Wrong author"}}`),
	)
	if result.Metadata.Author != "" {
		t.Fatalf("fragment ID overrode explicit URL: %+v", result.Metadata)
	}
}

func TestEmptyJSONLDAuthorListFallsBackToHTML(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		`<title>Page</title><meta name="author" content="HTML Author"><script type="application/ld+json">{"@type":"Article","author":[{}, {"name":" "}]}</script>`,
	)
	if result.Metadata.Author != "HTML Author" {
		t.Fatalf("empty authors became punctuation: %+v", result.Metadata)
	}
}

func TestJSONLDExactDepthAndNodeLimits(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{maxJSONLDDepth, maxJSONLDDepth + 1} {
		source := strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth)
		valid, exceeded, _ := boundedJSON(source, maxJSONLDNodes)
		if depth == maxJSONLDDepth && (!valid || exceeded) {
			t.Fatal("exact depth rejected")
		}
		if depth > maxJSONLDDepth && !exceeded {
			t.Fatal("depth limit bypassed")
		}
	}
	source := `[1,2]`
	valid, exceeded, nodes := boundedJSON(source, 4)
	if !valid || exceeded || nodes != 4 {
		t.Fatal("exact node budget rejected")
	}
	_, exceeded, _ = boundedJSON(source, 3)
	if !exceeded {
		t.Fatal("node limit bypassed")
	}
}
