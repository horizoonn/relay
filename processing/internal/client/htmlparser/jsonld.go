package htmlparser

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const (
	maxJSONLDScripts = 32
	maxJSONLDBytes   = 256 << 10
	maxJSONLDDepth   = 32
	maxJSONLDNodes   = 10_000
)

type articleMetadata struct {
	headline, description, author, publisher, published string
}

func readJSONLD(doc *goquery.Document, base *url.URL, canonical string) articleMetadata {
	var scripts []string
	total := 0
	doc.Find("script").Each(func(_ int, node *goquery.Selection) {
		if strings.EqualFold(strings.TrimSpace(node.AttrOr("type", "")), "application/ld+json") {
			content := node.Text()
			total += len(content)
			scripts = append(scripts, content)
		}
	})
	if len(scripts) > maxJSONLDScripts || total > maxJSONLDBytes {
		return articleMetadata{}
	}
	var candidates []map[string]any
	nodes := 0
	for _, script := range scripts {
		valid, exceeded, scanned := boundedJSON(script, maxJSONLDNodes-nodes)
		nodes += scanned
		if exceeded {
			return articleMetadata{}
		}
		if !valid {
			continue
		}
		var value any
		if err := json.Unmarshal(
			[]byte(script),
			&value,
			jsontext.AllowDuplicateNames(true),
			jsontext.AllowInvalidUTF8(true),
		); err != nil {
			continue
		}
		candidates = append(candidates, articleCandidates(value)...)
	}
	selected := selectArticle(candidates, base, canonical)
	if selected == nil {
		return articleMetadata{}
	}
	publisher, _ := selected["publisher"].(map[string]any)
	return articleMetadata{
		headline:    jsonString(selected["headline"]),
		description: jsonString(selected["description"]),
		author:      authorNames(selected["author"]),
		publisher:   jsonString(publisher["name"]),
		published:   jsonString(selected["datePublished"]),
	}
}

func boundedJSON(source string, budget int) (valid, exceeded bool, nodes int) {
	decoder := jsontext.NewDecoder(strings.NewReader(source), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	depth, roots := 0, 0
	for {
		token, err := decoder.ReadToken()
		if errors.Is(err, io.EOF) {
			return depth == 0 && roots == 1, false, nodes
		}
		if err != nil {
			return false, false, nodes
		}
		nodes++
		if nodes > budget {
			return false, true, nodes
		}
		kind := token.Kind()
		closing := kind == '}' || kind == ']'
		if depth == 0 && !closing {
			roots++
		}
		depth = decoder.StackDepth()
		if depth > maxJSONLDDepth {
			return false, true, nodes
		}
	}
}

func articleCandidates(value any) []map[string]any {
	var result []map[string]any
	switch node := value.(type) {
	case []any:
		for _, member := range node {
			result = append(result, articleCandidates(member)...)
		}
	case map[string]any:
		if articleType(node["@type"]) {
			result = append(result, node)
		}
		if graph, present := node["@graph"]; present {
			result = append(result, articleCandidates(graph)...)
		}
	}
	return result
}

func articleType(value any) bool {
	switch value := value.(type) {
	case string:
		kind := strings.TrimPrefix(strings.TrimPrefix(value, "https://schema.org/"), "http://schema.org/")
		switch kind {
		case "Article", "NewsArticle", "BlogPosting", "TechArticle", "ScholarlyArticle":
			return true
		}
	case []any:
		if slices.ContainsFunc(value, articleType) {
			return true
		}
	}
	return false
}

func selectArticle(candidates []map[string]any, base *url.URL, canonical string) map[string]any {
	var unlinked map[string]any
	unlinkedCount := 0
	for _, candidate := range candidates {
		mainPage := candidate["mainEntityOfPage"]
		if object, ok := mainPage.(map[string]any); ok {
			mainPage = object["@id"]
		}
		references := []string{jsonString(mainPage), jsonString(candidate["url"])}
		if references[0] == "" && references[1] == "" {
			references = []string{jsonString(candidate["@id"])}
		}
		linked, matches := false, true
		for _, reference := range references {
			if reference == "" {
				continue
			}
			linked = true
			resolved := metadataURL(base, reference)
			matches = matches && (samePage(resolved, base.String()) || (canonical != "" && samePage(resolved, canonical)))
		}
		if linked && matches {
			return candidate
		}
		if !linked {
			unlinked, unlinkedCount = candidate, unlinkedCount+1
		}
	}
	if unlinkedCount == 1 {
		return unlinked
	}
	return nil
}

func samePage(left, right string) bool {
	a, aErr := url.Parse(left)
	b, bErr := url.Parse(right)
	if aErr != nil || bErr != nil || a.Hostname() == "" || b.Hostname() == "" {
		return false
	}
	a.Fragment, a.RawFragment, b.Fragment, b.RawFragment = "", "", "", ""
	a.Host, b.Host = strings.ToLower(a.Host), strings.ToLower(b.Host)
	return a.String() == b.String()
}

func jsonString(value any) string {
	result, _ := value.(string)
	return result
}

func authorNames(value any) string {
	var names []string
	appendName := func(raw string) {
		if name := cleanText(raw, 0, domain.MaxNameRunes); name != "" {
			names = append(names, name)
		}
	}
	switch value := value.(type) {
	case string:
		return value
	case map[string]any:
		return jsonString(value["name"])
	case []any:
		for _, author := range value {
			switch author := author.(type) {
			case string:
				appendName(author)
			case map[string]any:
				appendName(jsonString(author["name"]))
			}
		}
	}
	return strings.Join(names, ", ")
}
