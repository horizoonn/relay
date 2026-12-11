package htmlparser

import (
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func cleanText(value string, maxBytes, maxRunes int) string {
	value = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if maxRunes > 0 {
		count := 0
		for offset := range value {
			if count == maxRunes {
				value = value[:offset]
				break
			}
			count++
		}
	}
	if maxBytes > 0 {
		value, _ = truncateUTF8(value, maxBytes)
	}
	return strings.TrimSpace(value)
}

func firstText(values []string, maxBytes, maxRunes int) string {
	for _, value := range values {
		if normalized := cleanText(value, maxBytes, maxRunes); normalized != "" {
			return normalized
		}
	}
	return ""
}

func truncateUTF8(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	end := limit
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end], true
}

func metadataURL(base *url.URL, values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" ||
			len(value) > domain.MaxMetadataURLBytes ||
			!utf8.ValidString(value) ||
			strings.ContainsFunc(value, unicode.IsControl) {
			continue
		}
		reference, err := url.Parse(value)
		if err != nil {
			continue
		}
		target := base.ResolveReference(reference)
		if (target.Scheme != "http" &&
			target.Scheme != "https") ||
			target.Hostname() == "" ||
			target.User != nil ||
			target.Opaque != "" {
			continue
		}
		normalized := target.String()
		if len(normalized) <= domain.MaxMetadataURLBytes {
			return normalized
		}
	}
	return ""
}

func publicationTime(values ...string) time.Time {
	for _, value := range values {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-0700"} {
			parsed, err := time.Parse(layout, strings.TrimSpace(value))
			if err == nil && !parsed.IsZero() && parsed.UTC().Year() >= 1 && parsed.UTC().Year() <= 9999 {
				return parsed.UTC()
			}
		}
	}
	return time.Time{}
}
