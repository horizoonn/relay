package htmlparser

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const fixtureURL = "https://example.com/articles/queue?utm=test"

func parseSource(t *testing.T, source string) domain.Result {
	t.Helper()
	result, err := Parse(t.Context(), fixtureURL, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := result.Validate(); err != nil {
		t.Fatal(err)
	}
	return result
}

func fixture(t *testing.T, name string) domain.Result {
	t.Helper()
	source, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return parseSource(t, string(source))
}

func TestArticleMetadataTextAndStructure(t *testing.T) {
	t.Parallel()
	result := fixture(t, "article-ru.html")
	if result.Outcome != domain.OutcomeReady || !result.Coverage.BodyAvailable || !result.Coverage.MetadataAvailable {
		t.Fatalf("unexpected result: %+v", result)
	}
	expected := domain.Metadata{
		Title:        "Статья о надёжной очереди",
		Description:  "Как сохранять результат и повторять доставку.",
		SiteName:     "Relay Notes",
		Author:       "Ильяс",
		ImageURL:     "https://example.com/cover.png",
		FaviconURL:   "https://example.com/favicon.ico",
		CanonicalURL: "https://example.com/articles/queue",
		PublishedAt:  time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC),
	}
	if result.Metadata != expected {
		t.Fatalf("metadata: got %+v, want %+v", result.Metadata, expected)
	}
	for _, fragment := range []string{
		"Processing сохраняет результат",
		"Проверяем актуальный запуск.",
		"State\tAction",
		"ready\tdeliver",
		"func deliver() {\n    if ready {\n        send(result)\n    }\n}",
	} {
		if !strings.Contains(result.PlainText, fragment) {
			t.Errorf("missing fragment %q in %q", fragment, result.PlainText)
		}
	}
	if !strings.Contains(result.PlainText, "\n\n") {
		t.Error("paragraph boundaries collapsed")
	}
	if strings.Contains(result.PlainText, "Footer noise") || strings.Contains(result.PlainText, "Login") {
		t.Error("navigation/footer in article body")
	}
	if len(result.Limitations) != 0 || result.ExtractorVersion != Version {
		t.Fatalf("unexpected extraction flags: %+v", result)
	}
}

func TestCardWithoutBodyIsReady(t *testing.T) {
	t.Parallel()
	result := fixture(t, "card-only.html")
	if result.Outcome != domain.OutcomeReady ||
		result.Coverage.BodyAvailable ||
		result.PlainText != "" ||
		len(result.Limitations) != 0 {
		t.Fatalf("unexpected card result: %+v", result)
	}
	if result.Metadata.Title != "Овальное зеркало 40×100 см" ||
		result.Metadata.ImageURL != "https://example.com/images/mirror.jpg" ||
		result.Metadata.SiteName != "example.com" {
		t.Fatalf("unexpected metadata: %+v", result.Metadata)
	}
}

func TestShortContentAndNegativePages(t *testing.T) {
	t.Parallel()
	short := fixture(t, "short.html")
	if !short.Coverage.BodyAvailable || !strings.Contains(short.PlainText, "Повторы безопасны.") {
		t.Fatalf("short useful text rejected: %+v", short)
	}
	for _, name := range []string{"navigation.html", "captcha.html", "login.html", "unsupported-browser.html"} {
		t.Run(name, func(t *testing.T) {
			result := fixture(t, name)
			if result.Outcome != domain.OutcomeFailed ||
				result.ErrorCode != domain.ErrorNoUsefulContent ||
				result.Metadata.HasValues() ||
				result.PlainText != "" {
				t.Fatalf("useless page accepted: %+v", result)
			}
		})
	}
	positive := fixture(t, "captcha-article.html")
	if !positive.Coverage.BodyAvailable {
		t.Fatalf("article about CAPTCHA rejected: %+v", positive)
	}
}

func TestHostnameAndCanonicalDoNotMakeEmptyPageUseful(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"",
		"<html><body></body></html>",
		`<html><head><link rel="canonical" href="/articles/queue"><link rel="icon" href="/favicon.ico"></head></html>`,
	} {
		result := parseSource(t, source)
		if result.Outcome != domain.OutcomeFailed || result.Coverage != (domain.Coverage{}) || result.Metadata.HasValues() {
			t.Fatalf("empty page acquired coverage: %+v", result)
		}
	}
}

func TestMetadataPriorityAndInvalidFallbacks(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		`<html><head><title>HTML</title><meta property="og:title" content="  "><meta name="twitter:title" content="Twitter &amp; title"><meta property="og:image" content="javascript:alert(1)"><meta name="twitter:image" content="../good.png"><meta property="og:description" content="  First  description  "><meta property="og:description" content="Second"><meta name="author" content="  HTML Author "><link rel="canonical" href="https://user:pass@evil.example/a"><link rel="canonical" href="/canonical"><base href="https://evil.example/"></head><body></body></html>`,
	)
	if result.Metadata.Title != "Twitter & title" ||
		result.Metadata.Description != "First description" ||
		result.Metadata.Author != "HTML Author" ||
		result.Metadata.ImageURL != "https://example.com/good.png" ||
		result.Metadata.CanonicalURL != "https://example.com/canonical" {
		t.Fatalf("priority or validation mismatch: %+v", result.Metadata)
	}
}

func TestStructuredMetadataFallbackPriority(t *testing.T) {
	t.Parallel()
	structured := `<script type="application/ld+json">{"@type":"Article","headline":"Structured title","description":"Structured description","author":{"name":"Structured author"},"publisher":{"name":"Structured publisher"},"datePublished":"2026-10-09T10:00:00Z"}</script>`
	for _, test := range []struct {
		name, extra, title, description, site string
	}{
		{
			name:        "structured-before-html",
			extra:       "",
			title:       "Structured title",
			description: "Structured description",
			site:        "Structured publisher",
		},
		{
			name:        "twitter-before-structured",
			extra:       `<meta name="twitter:title" content="Twitter title"><meta name="twitter:description" content="Twitter description">`,
			title:       "Twitter title",
			description: "Twitter description",
			site:        "Structured publisher",
		},
		{
			name:        "og-before-twitter",
			extra:       `<meta property="og:title" content="OG title"><meta name="twitter:title" content="Twitter title"><meta property="og:description" content="OG description"><meta name="twitter:description" content="Twitter description"><meta property="og:site_name" content="OG site">`,
			title:       "OG title",
			description: "OG description",
			site:        "OG site",
		},
		{
			name:        "html-description-before-structured",
			extra:       `<meta name="description" content="HTML description">`,
			title:       "Structured title",
			description: "HTML description",
			site:        "Structured publisher",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := parseSource(
				t,
				`<title>HTML title</title><meta name="author" content="HTML author"><meta property="article:published_time" content="2026-10-08T10:00:00Z">`+test.extra+structured,
			)
			metadata := result.Metadata
			if metadata.Title != test.title ||
				metadata.Description != test.description ||
				metadata.SiteName != test.site ||
				metadata.Author != "Structured author" ||
				metadata.PublishedAt != time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC) {
				t.Fatalf("metadata priority mismatch: %+v", metadata)
			}
		})
	}
}

func TestPublicationTimeIsUnambiguous(t *testing.T) {
	t.Parallel()
	for _, date := range []string{"01/02/2026", "2026-10-09", "2026-10-09T12:00:00", "0000-01-01T00:00:00Z", "bad"} {
		result := parseSource(t, `<title>Useful page</title><meta property="article:published_time" content="`+date+`">`)
		if !result.Metadata.PublishedAt.IsZero() {
			t.Fatalf("invented timezone/date for %q", date)
		}
	}
	result := parseSource(
		t,
		`<title>Useful page</title><meta property="article:published_time" content="2026-10-09T12:00:00.123+03:00">`,
	)
	if want := time.Date(2026, 10, 9, 9, 0, 0, 123_000_000, time.UTC); result.Metadata.PublishedAt != want {
		t.Fatalf("date not normalized to UTC: %v", result.Metadata.PublishedAt)
	}
}

func TestOutputBoundsAndUTF8(t *testing.T) {
	t.Parallel()
	source := `<title>` + strings.Repeat("Я", 600) + `</title><meta name="description" content="` + strings.Repeat("я", 5000) + `"><article><p>` + strings.Repeat("Содержательный текст про транзакции и очередь. ", 7000) + `</p></article>`
	result := parseSource(t, source)
	if utf8.RuneCountInString(result.Metadata.Title) != domain.MaxTitleRunes ||
		len(result.Metadata.Description) > domain.MaxDescriptionBytes {
		t.Fatal("metadata limits not enforced")
	}
	if len(result.PlainText) > domain.MaxTextBytes ||
		!utf8.ValidString(result.PlainText) ||
		!result.Coverage.TextTruncated ||
		!slices.Contains(result.Limitations, domain.LimitationTextTruncated) {
		t.Fatalf("invalid text truncation: bytes=%d flags=%+v", len(result.PlainText), result.Coverage)
	}
}

func TestParseInvalidInputAndCancellation(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"file:///etc/passwd", "https://user:pass@example.com/", "/relative"} {
		_, err := Parse(t.Context(), target, []byte("<p>test</p>"))
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("got %v", err)
		}
	}
	for _, input := range [][]byte{{0xff}, []byte(strings.Repeat("a", maxInputBytes+1))} {
		_, err := Parse(t.Context(), fixtureURL, input)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("got %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Parse(ctx, fixtureURL, []byte("<p>test</p>"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestNavigationBodyRejectedButCardRetained(t *testing.T) {
	t.Parallel()
	result := parseSource(
		t,
		`<title>Useful repository card</title><meta name="description" content="Project source code"><body><ul><li><a href="/home">Home</a></li><li><a href="/login">Login</a></li><li><a href="/help">Help</a></li></ul></body>`,
	)
	if result.Outcome != domain.OutcomeReady || result.Coverage.BodyAvailable {
		t.Fatalf("navigation in body: %+v", result)
	}
	if result.PlainText != "" {
		t.Fatal("rejected body leaked")
	}
}

func TestRealSiteNameMetadataIsUseful(t *testing.T) {
	t.Parallel()
	result := parseSource(t, `<meta property="og:site_name" content="Relay Notes">`)
	if result.Outcome != domain.OutcomeReady || result.Metadata.SiteName != "Relay Notes" {
		t.Fatalf("real metadata lost: %+v", result)
	}
}

func TestWhitespacePrefixDoesNotBecomeTruncatedBody(t *testing.T) {
	t.Parallel()
	source := `<title>Code example</title><article><pre><code>` + strings.Repeat(" ", domain.MaxTextBytes+1) + `useful_code()</code></pre></article>`
	result := parseSource(t, source)
	if result.Outcome != domain.OutcomeReady ||
		result.Coverage.BodyAvailable ||
		result.Coverage.TextTruncated ||
		!slices.Contains(result.Limitations, domain.LimitationBodyRejected) {
		t.Fatalf("whitespace-only prefix accepted: %+v", result)
	}
}

func TestLoginWithoutGenericTitleAndCloudflareError(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`<title>Company portal</title><meta name="description" content="Welcome"><body><form><p>Enter credentials.</p><input type="PASSWORD"></form></body>`,
		`<title>Attention Required! | Cloudflare</title><meta name="description" content="Protection"><body><p>Please complete the security check.</p></body>`,
	} {
		result := parseSource(t, source)
		if result.Outcome != domain.OutcomeFailed || result.Metadata.HasValues() {
			t.Fatalf("generic access screen accepted: %+v", result)
		}
	}
}
