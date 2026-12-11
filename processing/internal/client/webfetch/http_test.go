package webfetch

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func requireCode(t *testing.T, err error, code domain.ErrorCode, retryable bool) FetchError {
	t.Helper()
	var failure *FetchError
	if !errors.As(err, &failure) || failure.Code != code || failure.Retryable != retryable {
		t.Fatalf("got %v, want %s retryable=%v", err, code, retryable)
	}
	return *failure
}

func fixtureFetcher(t *testing.T, server *httptest.Server, cfg Config) *Fetcher {
	t.Helper()
	f, err := newFetcher(cfg,
		func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		},
		func(ctx context.Context, network, endpoint string) (net.Conn, error) {
			if endpoint != "8.8.8.8:80" && endpoint != "8.8.8.8:443" {
				return nil, errors.New("unchecked dial endpoint")
			}
			dialer := net.Dialer{}
			return dialer.DialContext(ctx, network, server.Listener.Addr().String())
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.CloseIdleConnections)
	return f
}

func TestFetchHTMLAndRedirect(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Host != "example.com" || r.Header.Get("User-Agent") != "Relay/1.0" {
			t.Error("original Host or agent not preserved")
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
			t.Error("credentials or referrer forwarded")
		}
		switch r.URL.Path {
		case "/start":
			w.Header().Set("Set-Cookie", "secret=private")
			http.Redirect(w, r, "/article?q=original#fragment", http.StatusFound)
		case "/article":
			if r.URL.RawQuery != "q=original" {
				t.Error("query changed")
			}
			w.Header().Set("Content-Type", "application/xhtml+xml; charset=utf-8")
			_, _ = io.WriteString(w, "<html><p>Привет мир</p></html>")
		default:
			t.Error("unexpected subresource request")
		}
	}))
	defer server.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	f := fixtureFetcher(t, server, DefaultConfig())
	document, err := f.Fetch(t.Context(), "http://example.com/start")
	if err != nil {
		t.Fatal(err)
	}
	if document.FinalURL != "http://example.com/article?q=original" || document.MediaType != "application/xhtml+xml" ||
		string(document.HTML) != "<html><p>Привет мир</p></html>" {
		t.Fatalf("unexpected document: %+v", document)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests=%d", requests.Load())
	}
}

func TestFetchRejectsRedirectDestinations(t *testing.T) {
	tests := []struct {
		location string
		code     domain.ErrorCode
	}{
		{
			location: "http://127.0.0.1/admin",
			code:     domain.ErrorBlockedDestination,
		},
		{
			location: "http://[::ffff:127.0.0.1]/admin",
			code:     domain.ErrorBlockedDestination,
		},
		{
			location: "http://169.254.169.254/latest/meta-data",
			code:     domain.ErrorBlockedDestination,
		},
		{
			location: "http://example.com:8080/",
			code:     domain.ErrorInvalidURL,
		},
		{
			location: "https://user:password@example.com/",
			code:     domain.ErrorInvalidURL,
		},
		{
			location: "file:///etc/passwd",
			code:     domain.ErrorInvalidURL,
		},
	}
	for _, tt := range tests {
		t.Run(tt.location, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", tt.location)
				w.WriteHeader(http.StatusFound)
			}))
			defer server.Close()
			f := fixtureFetcher(t, server, DefaultConfig())
			_, err := f.Fetch(t.Context(), "http://example.com/start")
			requireCode(t, err, tt.code, false)
			if calls.Load() != 1 {
				t.Fatal("redirect target was requested")
			}
		})
	}
}

func TestFetchDNSRebindingRedirect(t *testing.T) {
	var lookups, requests, dials atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Connection", "close")
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer server.Close()
	f, err := newFetcher(DefaultConfig(), func(context.Context, string, string) ([]netip.Addr, error) {
		if lookups.Add(1) == 1 {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}, func(ctx context.Context, network, endpoint string) (net.Conn, error) {
		dials.Add(1)
		if endpoint != "8.8.8.8:80" {
			return nil, errors.New("unchecked endpoint")
		}
		dialer := net.Dialer{}
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseIdleConnections()
	_, err = f.Fetch(t.Context(), "http://example.com/start")
	requireCode(t, err, domain.ErrorBlockedDestination, false)
	if lookups.Load() != 2 || requests.Load() != 1 || dials.Load() != 1 {
		t.Fatalf("lookups=%d requests=%d dials=%d", lookups.Load(), requests.Load(), dials.Load())
	}
}

func TestFetchRedirectLimit(t *testing.T) {
	for _, count := range []int{3, 4} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) <= int32(count) {
					http.Redirect(w, r, "/again", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<p>Done</p>")
			}))
			defer server.Close()
			f := fixtureFetcher(t, server, DefaultConfig())
			_, err := f.Fetch(t.Context(), "http://example.com/start")
			if count == 3 && err != nil {
				t.Fatal(err)
			}
			if count == 4 {
				requireCode(t, err, domain.ErrorFetchUnavailable, false)
			}
			if calls.Load() != 4 {
				t.Fatalf("calls=%d", calls.Load())
			}
		})
	}
}

func TestFetchResponseLimits(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = io.WriteString(writer, strings.Repeat("a", 256))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, contentType, encoding, body string
		configure                         func(*Config)
		chunked                           bool
		code                              domain.ErrorCode
	}{
		{
			name:        "encoded known length",
			contentType: "text/html",
			body:        strings.Repeat("a", 129),
			configure:   func(c *Config) { c.MaxEncodedBytes = 128 },
			code:        domain.ErrorResponseTooLarge,
		},
		{
			name:        "encoded chunked",
			contentType: "text/html",
			body:        strings.Repeat("a", 129),
			configure:   func(c *Config) { c.MaxEncodedBytes = 128 },
			chunked:     true,
			code:        domain.ErrorResponseTooLarge,
		},
		{
			name:        "decoded gzip bomb",
			contentType: "text/html",
			encoding:    "gzip",
			body:        compressed.String(),
			configure:   func(c *Config) { c.MaxDecodedBytes = 128 },
			code:        domain.ErrorResponseTooLarge,
		},
		{
			name:        "decoded identity",
			contentType: "text/html",
			body:        strings.Repeat("a", 129),
			configure:   func(c *Config) { c.MaxDecodedBytes = 128 },
			code:        domain.ErrorResponseTooLarge,
		},
		{
			name:        "UTF8 expansion",
			contentType: "text/html; charset=windows-1251",
			body:        strings.Repeat("\xcf", 65),
			configure:   func(c *Config) { c.MaxUTF8Bytes = 128 },
			code:        domain.ErrorResponseTooLarge,
		},
		{
			name:        "JSON",
			contentType: "application/json",
			body:        "{}",
			code:        domain.ErrorUnsupportedMediaType,
		},
		{
			name:        "missing MIME",
			contentType: "",
			body:        "<p>text</p>",
			chunked:     true,
			code:        domain.ErrorUnsupportedMediaType,
		},
		{
			name:        "unsupported compression",
			contentType: "text/html",
			encoding:    "br",
			body:        "compressed",
			code:        domain.ErrorUnsupportedMediaType,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = []string{tt.contentType}
				if tt.encoding != "" {
					w.Header().Set("Content-Encoding", tt.encoding)
				}
				if tt.chunked {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()
			cfg := DefaultConfig()
			if tt.configure != nil {
				tt.configure(&cfg)
			}
			f := fixtureFetcher(t, server, cfg)
			_, err := f.Fetch(t.Context(), "http://example.com/")
			requireCode(t, err, tt.code, false)
		})
	}
}

func TestFetchLegacyCharsetAndExactLimits(t *testing.T) {
	for _, contentType := range []string{"text/html; charset=windows-1251", "text/html"} {
		t.Run(contentType, func(t *testing.T) {
			body := "<p>\xcf\xf0\xe8\xe2\xe5\xf2</p>"
			want := "<p>Привет</p>"
			if contentType == "text/html" {
				body = "<meta charset=windows-1251>" + body
				want = "<meta charset=windows-1251>" + want
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", contentType)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			cfg := DefaultConfig()
			cfg.MaxEncodedBytes, cfg.MaxDecodedBytes, cfg.MaxUTF8Bytes = int64(len(body)), int64(len(body)), int64(len(want))
			f := fixtureFetcher(t, server, cfg)
			document, err := f.Fetch(t.Context(), "http://example.com/")
			if err != nil {
				t.Fatal(err)
			}
			if string(document.HTML) != want {
				t.Fatalf("got %q, want %q", document.HTML, want)
			}
		})
	}
}

func TestFetchRejectsOversizedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Large", strings.Repeat("a", 4096))
		_, _ = io.WriteString(w, "<p>text</p>")
	}))
	defer server.Close()
	cfg := DefaultConfig()
	cfg.MaxHeaderBytes = 1024
	f := fixtureFetcher(t, server, cfg)
	_, err := f.Fetch(t.Context(), "http://example.com/")
	requireCode(t, err, domain.ErrorFetchUnavailable, false)
}

func TestFetchTLSVerificationAndSNI(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" {
			t.Error("TLS SNI lost original hostname")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<p>secure</p>")
	}))
	defer server.Close()
	f := fixtureFetcher(t, server, DefaultConfig())
	_, err := f.Fetch(t.Context(), "https://example.com/")
	requireCode(t, err, domain.ErrorFetchUnavailable, false)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	f.transport.TLSClientConfig.RootCAs = roots
	document, err := f.Fetch(t.Context(), "https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if string(document.HTML) != "<p>secure</p>" {
		t.Fatal("unexpected TLS response")
	}
	_, err = f.Fetch(t.Context(), "https://wrong.example/")
	requireCode(t, err, domain.ErrorFetchUnavailable, false)
}

func TestFetchTimeoutCancellationAndSlot(t *testing.T) {
	entered := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	defer server.Close()
	cfg := DefaultConfig()
	cfg.Timeout, cfg.Concurrency = time.Second, 1
	f := fixtureFetcher(t, server, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := f.Fetch(ctx, "http://example.com/"); first <- err }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not start")
	}
	secondCtx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	_, err := f.Fetch(secondCtx, "http://example.com/")
	requireCode(t, err, domain.ErrorFetchTimeout, true)
	select {
	case <-entered:
		t.Fatal("second request bypassed concurrency limit")
	default:
	}
	cancel()
	if err = <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	_, err = f.Fetch(t.Context(), "http://example.com/")
	requireCode(t, err, domain.ErrorFetchTimeout, true)
}

func TestFetchTimeoutIncludesRedirectsAndBody(t *testing.T) {
	for _, phase := range []string{"redirects", "body"} {
		t.Run(phase, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if phase == "redirects" {
					select {
					case <-time.After(40 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
					http.Redirect(w, r, "/again", http.StatusFound)
				} else {
					w.Header().Set("Content-Type", "text/html")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				}
			}))
			defer server.Close()
			cfg := DefaultConfig()
			cfg.Timeout = 90 * time.Millisecond
			f := fixtureFetcher(t, server, cfg)
			_, err := f.Fetch(t.Context(), "http://example.com/start")
			requireCode(t, err, domain.ErrorFetchTimeout, true)
			if phase == "redirects" && calls.Load() > 3 {
				t.Fatal("timeout restarted after each redirect")
			}
		})
	}
}

func TestFetchStatusClassificationAndSafeErrors(t *testing.T) {
	tests := []struct {
		status int
		code   domain.ErrorCode
		retry  bool
	}{
		{
			status: 401,
			code:   domain.ErrorHTTPAccessDenied,
			retry:  false,
		},
		{
			status: 403,
			code:   domain.ErrorHTTPAccessDenied,
			retry:  false,
		},
		{
			status: 404,
			code:   domain.ErrorHTTPNotFound,
			retry:  false,
		},
		{
			status: 410,
			code:   domain.ErrorHTTPNotFound,
			retry:  false,
		},
		{
			status: 408,
			code:   domain.ErrorFetchTimeout,
			retry:  true,
		},
		{
			status: 429,
			code:   domain.ErrorHTTPRateLimited,
			retry:  true,
		},
		{
			status: 502,
			code:   domain.ErrorFetchUnavailable,
			retry:  true,
		},
		{
			status: 503,
			code:   domain.ErrorFetchUnavailable,
			retry:  true,
		},
		{
			status: 504,
			code:   domain.ErrorFetchUnavailable,
			retry:  true,
		},
		{
			status: 500,
			code:   domain.ErrorFetchUnavailable,
			retry:  false,
		},
		{
			status: 206,
			code:   domain.ErrorFetchUnavailable,
			retry:  false,
		},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "99999")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, "private response data")
			}))
			defer server.Close()
			f := fixtureFetcher(t, server, DefaultConfig())
			_, err := f.Fetch(t.Context(), "http://example.com/private?token=secret")
			failure := requireCode(t, err, tt.code, tt.retry)
			if strings.Contains(err.Error(), "secret") ||
				strings.Contains(err.Error(), "example.com") ||
				strings.Contains(err.Error(), "private") {
				t.Fatal("sensitive fetch data in error")
			}
			if tt.status == 429 && failure.RetryAfter != 5*time.Minute {
				t.Fatal("Retry-After not capped")
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		value string
		want  time.Duration
	}{
		{
			value: "",
			want:  0,
		},
		{
			value: "0",
			want:  0,
		},
		{
			value: "-1",
			want:  0,
		},
		{
			value: "broken",
			want:  0,
		},
		{
			value: " 15 ",
			want:  15 * time.Second,
		},
		{
			value: "18446744073709551615",
			want:  5 * time.Minute,
		},
		{
			value: now.Add(time.Minute).Format(http.TimeFormat),
			want:  time.Minute,
		},
		{
			value: now.Add(-time.Minute).Format(http.TimeFormat),
			want:  0,
		},
		{
			value: now.Add(time.Hour).Format(http.TimeFormat),
			want:  5 * time.Minute,
		},
	}
	for _, tt := range tests {
		if got := parseRetryAfter(tt.value, now); got != tt.want {
			t.Fatalf("%q: got %v, want %v", tt.value, got, tt.want)
		}
	}
}

func TestNewAndInvalidConfig(t *testing.T) {
	f, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseIdleConnections()
	changes := []func(*Config){
		func(c *Config) { c.Timeout = 0 },
		func(c *Config) { c.Timeout = 11 * time.Second },
		func(c *Config) { c.MaxHeaderBytes = 0 },
		func(c *Config) { c.MaxEncodedBytes = 0 },
		func(c *Config) { c.MaxDecodedBytes = 0 },
		func(c *Config) { c.MaxUTF8Bytes = 0 },
		func(c *Config) { c.MaxUTF8Bytes = 5 << 20 },
		func(c *Config) { c.Concurrency = 0 },
		func(c *Config) { c.Concurrency = 5 },
	}
	for _, change := range changes {
		cfg := DefaultConfig()
		change(&cfg)
		if _, err = New(cfg); err == nil {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
	}
}

func TestFetchCancellationStopsDNS(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	f, err := newFetcher(DefaultConfig(), func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	}, func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("DNS should not complete")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseIdleConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, fetchErr := f.Fetch(ctx, "http://example.com/"); done <- fetchErr }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("DNS did not start")
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("DNS kept running after fetch cancellation")
	}
}

func TestFetchCancellationStopsTLSHandshake(t *testing.T) {
	peer, connection := net.Pipe()
	defer func() { _ = peer.Close() }()
	var bytesRead atomic.Int64
	stopped := make(chan struct{})
	go func() {
		buffer := make([]byte, 1024)
		for {
			n, err := peer.Read(buffer)
			bytesRead.Add(int64(n))
			if err != nil {
				close(stopped)
				return
			}
		}
	}()
	f, err := newFetcher(DefaultConfig(), func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}, func(context.Context, string, string) (net.Conn, error) { return connection, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer f.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = f.Fetch(ctx, "https://example.com/")
	requireCode(t, err, domain.ErrorFetchTimeout, true)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("TLS connection stayed open after the fetch deadline")
	}
	if bytesRead.Load() == 0 {
		t.Fatal("TLS handshake did not start")
	}
}

func TestFetchGzipIntegrity(t *testing.T) {
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	want := "<p>Привет</p>"
	if _, err := io.WriteString(writer, want); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []bool{false, true} {
		t.Run(strconv.FormatBool(corrupt), func(t *testing.T) {
			body := bytes.Clone(encoded.Bytes())
			if corrupt {
				body[len(body)-1] ^= 1
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Encoding", "gzip")
				_, _ = w.Write(body)
			}))
			defer server.Close()
			f := fixtureFetcher(t, server, DefaultConfig())
			document, err := f.Fetch(t.Context(), "http://example.com/")
			if corrupt {
				requireCode(t, err, domain.ErrorFetchUnavailable, false)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(document.HTML) != want {
				t.Fatalf("got %q", document.HTML)
			}
		})
	}
}
