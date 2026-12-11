package htmlparser

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

const (
	contentElements   = "p, li, pre, code, td, th, blockquote"
	excludedAncestors = "nav, header, footer, aside, form, button, script, style, template, noscript, [hidden], [aria-hidden='true']"
	hiddenControls    = "nav, header, footer, aside, template, noscript, [hidden], [aria-hidden='true']"
)

var (
	contentMatcher       = cascadia.MustCompile(contentElements)
	excludedMatcher      = cascadia.MustCompile(excludedAncestors)
	hiddenControlMatcher = cascadia.MustCompile(hiddenControls)
	challengeMatcher     = goquery.Single("#challenge-form, #cf-challenge-running, #cf-challenge-stage, form[action*='/cdn-cgi/challenge']")
	titleMatcher         = goquery.Single("title")
	headingMatcher       = goquery.Single("h1")
)

func hasContent(doc *goquery.Document) bool {
	useful := false
	doc.FindMatcher(contentMatcher).EachWithBreak(func(_ int, node *goquery.Selection) bool {
		if node.ClosestMatcher(excludedMatcher).Length() == 0 && strings.TrimSpace(node.Text()) != "" {
			useful = true
			return false
		}
		return true
	})
	return useful
}

func blockedPage(doc *goquery.Document) bool {
	if doc.FindMatcher(challengeMatcher).Length() > 0 {
		return true
	}
	password := false
	doc.Find("input").EachWithBreak(func(_ int, input *goquery.Selection) bool {
		password = strings.EqualFold(input.AttrOr("type", ""), "password") &&
			input.ClosestMatcher(hiddenControlMatcher).Length() == 0
		return !password
	})
	if password && !hasContent(doc) {
		return true
	}
	title := strings.Trim(strings.ToLower(cleanText(doc.FindMatcher(titleMatcher).Text(), 0, 0)), " .!…")
	heading := strings.Trim(strings.ToLower(cleanText(doc.FindMatcher(headingMatcher).Text(), 0, 0)), " .!…")
	for _, value := range []string{title, heading} {
		switch value {
		case "just a moment", "checking your browser", "verify you are human", "captcha", "access denied", "attention required | cloudflare", "attention required! | cloudflare",
			"проверка безопасности", "доступ ограничен", "подтвердите, что вы человек", "unsupported browser", "browser not supported", "неподдерживаемый браузер":
			if !articleContent(doc) {
				return true
			}
		case "sign in", "log in", "login", "вход", "войти", "verify your identity", "enter verification code", "verification code", "подтверждение входа", "введите код":
			if !articleContent(doc) && (password || passwordlessControl(doc)) {
				return true
			}
		}
	}
	return false
}

func articleContent(doc *goquery.Document) bool {
	useful := false
	doc.Find("article").EachWithBreak(func(_ int, article *goquery.Selection) bool {
		useful = hasContent(goquery.NewDocumentFromNode(article.Nodes[0]))
		return !useful
	})
	return useful
}

func passwordlessControl(doc *goquery.Document) bool {
	found := false
	doc.Find("input, form, button, a").EachWithBreak(func(_ int, node *goquery.Selection) bool {
		if node.ClosestMatcher(hiddenControlMatcher).Length() > 0 {
			return true
		}
		switch goquery.NodeName(node) {
		case "input":
			found = strings.EqualFold(node.AttrOr("type", ""), "email") ||
				strings.EqualFold(node.AttrOr("autocomplete", ""), "one-time-code")
		case "form":
			found = authenticationAction(node.AttrOr("action", ""))
		case "button", "a":
			label := strings.ToLower(cleanText(node.Text(), 0, 0))
			for _, prefix := range []string{
				"continue with ",
				"sign in with ",
				"log in with ",
				"продолжить с ",
				"войти через ",
			} {
				if strings.HasPrefix(label, prefix) {
					found = true
					break
				}
			}
		}
		return !found
	})
	return found
}

func authenticationAction(action string) bool {
	target, err := url.Parse(action)
	if err != nil {
		return false
	}
	for segment := range strings.SplitSeq(strings.ToLower(target.Path), "/") {
		switch segment {
		case "oauth", "oauth2", "auth", "authorize", "sso", "login", "signin", "sign-in":
			return true
		}
	}
	return false
}

func usefulBody(source *goquery.Document, node *html.Node) bool {
	if node == nil || !hasContent(source) {
		return false
	}
	body := goquery.NewDocumentFromNode(node)
	if !hasContent(body) {
		return false
	}
	text := cleanText(body.Text(), 0, 0)
	if text == "" {
		return false
	}
	linkedRunes := 0
	body.Find("a").Each(func(_ int, link *goquery.Selection) {
		linkedRunes += utf8.RuneCountInString(cleanText(link.Text(), 0, 0))
	})
	return linkedRunes*5 < utf8.RuneCountInString(text)*4
}
