package htmlparser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/PuerkitoBio/goquery"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const (
	Version       = "readeck-v2.1.2+relay-html-v3"
	maxInputBytes = 4 << 20
)

var ErrInvalidInput = errors.New("invalid HTML parser input")

func Parse(ctx context.Context, finalURL string, source []byte) (domain.Result, error) {
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	base, err := inputURL(finalURL, source)
	if err != nil {
		return domain.Result{}, err
	}
	if tokenErr := checkTokens(ctx, source); tokenErr != nil {
		if ctx.Err() != nil {
			return domain.Result{}, ctx.Err()
		}
		return failed(domain.ErrorParserError), nil
	}
	doc, parseErr := goquery.NewDocumentFromReader(bytes.NewReader(source))
	result := failed(domain.ErrorParserError)
	if parseErr == nil && withinDOMBudget(doc.Nodes[0]) {
		result, err = extract(ctx, doc, base)
		if err != nil {
			return domain.Result{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	if err := result.Validate(); err != nil {
		return domain.Result{}, fmt.Errorf("validate parser output: %w", err)
	}
	return result, nil
}

func inputURL(finalURL string, source []byte) (*url.URL, error) {
	base, err := url.Parse(finalURL)
	if err != nil || len(finalURL) > domain.MaxFinalURLBytes || !utf8.ValidString(finalURL) || strings.ContainsFunc(finalURL, unicode.IsControl) ||
		(base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || base.Opaque != "" ||
		len(source) > maxInputBytes || !utf8.Valid(source) {
		return nil, ErrInvalidInput
	}
	base.Fragment, base.RawFragment = "", ""
	return base, nil
}

func extract(ctx context.Context, doc *goquery.Document, base *url.URL) (domain.Result, error) {
	if blockedPage(doc) {
		return failed(domain.ErrorNoUsefulContent), nil
	}
	page := readPageMetadata(doc, base)
	structured := readJSONLD(doc, base, page.canonical)
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	parser := readability.NewParser()
	parser.DisableJSONLD = true
	parser.MaxElemsToParse = maxDOMNodes
	article, articleErr := parser.ParseDocument(doc.Nodes[0], base)
	text, rejected, truncated, renderErr := articleText(doc, article)
	metadata := mergeMetadata(page, structured, article, base, text != "")
	result := domain.Result{
		Metadata:         metadata,
		PlainText:        text,
		ExtractorVersion: Version,
	}
	if articleErr != nil || renderErr != nil {
		result.Limitations = append(result.Limitations, domain.LimitationParserError)
	}
	if rejected {
		result.Limitations = append(result.Limitations, domain.LimitationBodyRejected)
	}
	if truncated {
		result.Limitations = append(result.Limitations, domain.LimitationTextTruncated)
	}
	if text == "" && !usefulCard(metadata) {
		if articleErr != nil || renderErr != nil {
			result = failed(domain.ErrorParserError)
		} else {
			result = failed(domain.ErrorNoUsefulContent)
		}
	} else {
		if metadata.HasValues() && metadata.SiteName == "" {
			metadata.SiteName = cleanText(base.Hostname(), 0, domain.MaxNameRunes)
		}
		result.Metadata = metadata
		result.Outcome = domain.OutcomeReady
		result.Coverage = domain.Coverage{
			MetadataAvailable: metadata.HasValues(),
			BodyAvailable:     text != "",
			TextTruncated:     truncated,
		}
	}
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	return result, nil
}

func failed(code domain.ErrorCode) domain.Result {
	return domain.Result{
		Outcome:          domain.OutcomeFailed,
		ErrorCode:        code,
		ExtractorVersion: Version,
	}
}

func articleText(
	doc *goquery.Document,
	article readability.Article,
) (text string, rejected, truncated bool, err error) {
	if article.Node == nil {
		return "", false, false, nil
	}
	var output bytes.Buffer
	if err := article.RenderText(&output); err != nil {
		return "", false, false, err
	}
	text = strings.ReplaceAll(output.String(), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\x00", "")
	text = strings.Trim(text, "\n")
	if strings.TrimSpace(text) == "" {
		return "", false, false, nil
	}
	if !usefulBody(doc, article.Node) {
		return "", true, false, nil
	}
	text, truncated = truncateUTF8(text, domain.MaxTextBytes)
	if strings.TrimSpace(text) == "" {
		return "", true, false, nil
	}
	return text, false, truncated, nil
}
