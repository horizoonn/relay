package htmlparser

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestComplexHTMLReturnsFailedWithoutMetadata(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`<title>Useful title</title>` + strings.Repeat(`<p>x</p>`, (maxInputBytes-100)/8),
		`<title>Useful title</title>` + strings.Repeat(`<p>x`, (maxInputBytes-100)/4),
		`<title>Useful title</title>` + strings.Repeat(`<br>`, maxDOMNodes),
		`<title>Useful title</title>` + strings.Repeat(`<div>`, maxDOMDepth) + `<p>Article</p>` + strings.Repeat(`</div>`, maxDOMDepth),
	} {
		result := parseSource(t, source)
		if result.Outcome != domain.OutcomeFailed ||
			result.ErrorCode != domain.ErrorParserError ||
			result.Metadata.HasValues() ||
			result.Coverage != (domain.Coverage{}) ||
			result.PlainText != "" {
			t.Fatalf("complex page retained an extraction: %+v", result)
		}
	}
}

func TestTokenBudgetAndCancellation(t *testing.T) {
	t.Parallel()
	source := bytes.Repeat([]byte("<!--x-->"), maxHTMLTokens)
	if err := checkTokens(t.Context(), source); err != nil {
		t.Fatal("input at token budget rejected", err)
	}
	source = append(source, []byte("<!--x-->")...)
	if err := checkTokens(t.Context(), source); !errors.Is(err, errComplexHTML) {
		t.Fatal("input over token budget accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := checkTokens(ctx, source); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled tokenization accepted", err)
	}
}

func TestDOMBudgetBoundaries(t *testing.T) {
	t.Parallel()
	root := &html.Node{Type: html.DocumentNode}
	for range maxDOMNodes - 1 {
		root.AppendChild(&html.Node{Type: html.CommentNode})
	}
	if !withinDOMBudget(root) {
		t.Fatal("tree at node budget rejected")
	}
	root.AppendChild(&html.Node{Type: html.CommentNode})
	if withinDOMBudget(root) {
		t.Fatal("tree over node budget accepted")
	}
	root = &html.Node{Type: html.DocumentNode}
	leaf := root
	for range maxDOMDepth - 1 {
		child := &html.Node{
			Type: html.ElementNode,
			Data: "div",
		}
		leaf.AppendChild(child)
		leaf = child
	}
	if !withinDOMBudget(root) {
		t.Fatal("tree at depth budget rejected")
	}
	leaf.AppendChild(&html.Node{
		Type: html.TextNode,
		Data: "x",
	})
	if withinDOMBudget(root) {
		t.Fatal("tree over depth budget accepted")
	}
}
