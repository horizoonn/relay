package htmlparser

import (
	"net/url"
	"strings"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/PuerkitoBio/goquery"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type pageMetadata struct {
	values    map[string][]string
	title     string
	favicon   string
	canonical string
}

func readPageMetadata(doc *goquery.Document, base *url.URL) pageMetadata {
	result := pageMetadata{
		values: make(map[string][]string),
		title:  doc.Find("title").First().Text(),
	}
	doc.Find("meta").Each(func(_ int, node *goquery.Selection) {
		value := node.AttrOr("content", "")
		for _, attribute := range []string{"property", "name"} {
			key := strings.ToLower(strings.TrimSpace(node.AttrOr(attribute, "")))
			if key != "" {
				result.values[key] = append(result.values[key], value)
			}
		}
	})
	doc.Find("link[href]").Each(func(_ int, node *goquery.Selection) {
		for relation := range strings.FieldsSeq(strings.ToLower(node.AttrOr("rel", ""))) {
			switch relation {
			case "canonical":
				if result.canonical == "" {
					result.canonical = metadataURL(base, node.AttrOr("href", ""))
				}
			case "icon":
				if result.favicon == "" {
					result.favicon = metadataURL(base, node.AttrOr("href", ""))
				}
			}
		}
	})
	return result
}

func (m pageMetadata) candidates(keys ...string) []string {
	var values []string
	for _, key := range keys {
		values = append(values, m.values[key]...)
	}
	return values
}

func mergeMetadata(
	page pageMetadata,
	structured articleMetadata,
	article readability.Article,
	base *url.URL,
	bodyAvailable bool,
) domain.Metadata {
	title := append(page.candidates("og:title", "twitter:title"), structured.headline, article.Title(), page.title)
	description := append(page.candidates("og:description", "twitter:description", "description"), structured.description)
	description = append(description, page.candidates("dc:description", "dcterm:description")...)
	if bodyAvailable {
		description = append(description, article.Excerpt())
	}
	site := append(page.candidates("og:site_name"), structured.publisher, article.SiteName())
	author := append([]string{structured.author}, page.candidates("author")...)
	author = append(author, article.Byline())
	images := append(page.candidates("og:image", "twitter:image"), article.ImageURL())
	dates := append(
		[]string{structured.published},
		page.candidates(
			"article:published_time",
			"dcterms.available",
			"dcterms.created",
			"dcterms.issued",
			"parsely-pub-date",
		)...,
	)
	result := domain.Metadata{
		Title:        firstText(title, 0, domain.MaxTitleRunes),
		Description:  firstText(description, domain.MaxDescriptionBytes, 0),
		SiteName:     firstText(site, 0, domain.MaxNameRunes),
		Author:       firstText(author, 0, domain.MaxNameRunes),
		ImageURL:     metadataURL(base, images...),
		FaviconURL:   page.favicon,
		CanonicalURL: page.canonical,
		PublishedAt:  publicationTime(dates...),
	}
	return result
}

func usefulCard(metadata domain.Metadata) bool {
	return metadata.Title != "" ||
		metadata.Description != "" ||
		metadata.SiteName != "" ||
		metadata.Author != "" ||
		metadata.ImageURL != "" ||
		!metadata.PublishedAt.IsZero()
}
