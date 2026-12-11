package webfetch

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (f *Fetcher) readDocument(ctx context.Context, response *http.Response) (Document, error) {
	if response.StatusCode != http.StatusOK {
		return Document{}, statusError(response.StatusCode, response.Header.Get("Retry-After"), time.Now())
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || (mediaType != "text/html" && mediaType != "application/xhtml+xml") {
		return Document{}, &FetchError{Code: domain.ErrorUnsupportedMediaType}
	}
	if response.ContentLength > f.config.MaxEncodedBytes {
		return Document{}, &FetchError{Code: domain.ErrorResponseTooLarge}
	}
	encoded := &boundedReader{
		reader:    response.Body,
		remaining: f.config.MaxEncodedBytes,
	}
	var decoded io.Reader = encoded
	switch strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip":
		compressed, gzipErr := gzip.NewReader(encoded)
		if gzipErr != nil {
			return Document{}, gzipErr
		}
		defer func() { _ = compressed.Close() }()
		decoded = compressed
	default:
		return Document{}, &FetchError{Code: domain.ErrorUnsupportedMediaType}
	}
	html, err := readBounded(decoded, f.config.MaxDecodedBytes)
	if err != nil {
		return Document{}, err
	}
	if looksBinary(html) {
		return Document{}, &FetchError{Code: domain.ErrorUnsupportedMediaType}
	}
	utf8Reader, err := charset.NewReader(bytes.NewReader(html), response.Header.Get("Content-Type"))
	if err != nil {
		return Document{}, &FetchError{Code: domain.ErrorUnsupportedMediaType}
	}
	html, err = readBounded(utf8Reader, f.config.MaxUTF8Bytes)
	if err != nil {
		return Document{}, err
	}
	if ctx.Err() != nil {
		return Document{}, ctx.Err()
	}
	if !utf8.Valid(html) {
		return Document{}, &FetchError{Code: domain.ErrorUnsupportedMediaType}
	}
	return Document{
		MediaType: mediaType,
		HTML:      html,
	}, nil
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(&boundedReader{
		reader:    reader,
		remaining: limit,
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

type boundedReader struct {
	reader    io.Reader
	remaining int64
}

func (r *boundedReader) Read(buffer []byte) (int, error) {
	if int64(len(buffer)) > r.remaining+1 {
		buffer = buffer[:r.remaining+1]
	}
	n, err := r.reader.Read(buffer)
	r.remaining -= int64(n)
	if r.remaining < 0 {
		return n, &FetchError{Code: domain.ErrorResponseTooLarge}
	}
	return n, err
}

// Transport detaches dial cancellation to allow connection reuse, but preserves
// context values. Carry the operation context so DNS and TLS cannot outlive it.
func looksBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
		return false
	}
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	detected := http.DetectContentType(sample)
	media, _, err := mime.ParseMediaType(detected)
	if err != nil {
		return false
	}
	switch {
	case strings.HasPrefix(media, "text/"),
		media == "application/xhtml+xml",
		media == "application/xml",
		media == "application/octet-stream":
		return false
	default:
		return true
	}
}
