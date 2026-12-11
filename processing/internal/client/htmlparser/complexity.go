package htmlparser

import (
	"bytes"
	"context"
	"errors"
	"io"

	"golang.org/x/net/html"
)

const (
	maxHTMLTokens = 100_000
	maxDOMNodes   = 50_000
	maxDOMDepth   = 256
)

var errComplexHTML = errors.New("HTML complexity budget exceeded")

func checkTokens(ctx context.Context, source []byte) error {
	tokenizer := html.NewTokenizer(bytes.NewReader(source))
	tokenizer.SetMaxBuf(maxInputBytes)
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if tokenizer.Next() == html.ErrorToken {
			if errors.Is(tokenizer.Err(), io.EOF) {
				return nil
			}
			return tokenizer.Err()
		}
		if count >= maxHTMLTokens {
			return errComplexHTML
		}
	}
}

func withinDOMBudget(root *html.Node) bool {
	node, count, depth := root, 0, 1
	for node != nil {
		count++
		if count > maxDOMNodes || depth > maxDOMDepth {
			return false
		}
		if node.FirstChild != nil {
			node = node.FirstChild
			depth++
			continue
		}
		for node != root && node.NextSibling == nil {
			node = node.Parent
			depth--
		}
		if node == root {
			return true
		}
		node = node.NextSibling
	}
	return true
}
