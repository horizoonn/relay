package webfetch

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type Document = domain.WebDocument

type Fetcher struct {
	config    Config
	client    *http.Client
	transport *http.Transport
	slots     chan struct{}
}

func New(cfg Config) (*Fetcher, error) {
	dialer := &net.Dialer{Timeout: cfg.Timeout}
	resolver := &net.Resolver{PreferGo: true}
	return newFetcher(cfg, resolver.LookupNetIP, dialer.DialContext)
}

func newFetcher(cfg Config, lookup lookupFunc, dial dialFunc) (*Fetcher, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate fetch config: %w", err)
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            safeDial(lookup, dial),
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    cfg.Timeout,
		ResponseHeaderTimeout:  cfg.Timeout,
		MaxResponseHeaderBytes: cfg.MaxHeaderBytes,
		DisableCompression:     true,
		MaxIdleConns:           cfg.Concurrency,
		MaxIdleConnsPerHost:    cfg.Concurrency,
		IdleConnTimeout:        30 * time.Second,
	}
	transport.DialTLSContext = safeDialTLS(transport.DialContext, transport.TLSClientConfig)
	return &Fetcher{
		config:    cfg,
		transport: transport,
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		slots: make(chan struct{}, cfg.Concurrency),
	}, nil
}

func (f *Fetcher) CloseIdleConnections() { f.transport.CloseIdleConnections() }

func (f *Fetcher) Fetch(parent context.Context, rawURL string) (Document, error) {
	ctx, cancel := context.WithTimeout(parent, f.config.Timeout)
	defer cancel()
	target, err := parseURL(rawURL)
	if err != nil {
		return Document{}, err
	}
	select {
	case f.slots <- struct{}{}:
		defer func() { <-f.slots }()
	case <-ctx.Done():
		return Document{}, classifyError(ctx, ctx.Err())
	}
	for redirects := 0; ; redirects++ {
		request, requestErr := http.NewRequestWithContext(
			context.WithValue(ctx, operationContextKey{}, ctx),
			http.MethodGet,
			target.String(),
			nil,
		)
		if requestErr != nil {
			return Document{}, &FetchError{Code: domain.ErrorInvalidURL}
		}
		request.Header.Set("User-Agent", "Relay/1.0")
		request.Header.Set("Accept", "text/html, application/xhtml+xml")
		request.Header.Set("Accept-Encoding", "gzip")
		response, responseErr := f.client.Do(request)
		if responseErr != nil {
			return Document{}, classifyError(ctx, responseErr)
		}
		if isRedirect(response.StatusCode) {
			location, locationErr := response.Location()
			_ = response.Body.Close()
			if locationErr != nil {
				return Document{}, &FetchError{Code: domain.ErrorInvalidURL}
			}
			if redirects >= maxRedirects {
				return Document{}, &FetchError{Code: domain.ErrorFetchUnavailable}
			}
			nextTarget, parseErr := parseURL(location.String())
			if parseErr != nil {
				return Document{}, parseErr
			}
			if target.Scheme == "https" && nextTarget.Scheme == "http" {
				return Document{}, &FetchError{Code: domain.ErrorBlockedDestination}
			}
			target = nextTarget
			continue
		}
		document, readErr := f.readDocument(ctx, response)
		_ = response.Body.Close()
		if readErr != nil {
			return Document{}, classifyError(ctx, readErr)
		}
		document.FinalURL = target.String()
		return document, nil
	}
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}
