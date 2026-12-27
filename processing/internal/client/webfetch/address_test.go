package webfetch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestPublicAddress(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"::ffff:8.8.8.8",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
	}
	for _, value := range allowed {
		t.Run(value, func(t *testing.T) {
			if !publicAddress(netip.MustParseAddr(value)) {
				t.Fatal("public destination rejected")
			}
		})
	}
	blocked := []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "100.64.0.1", "100.127.255.255", "127.0.0.1",
		"169.254.169.254", "172.16.0.1", "172.31.255.255", "192.0.0.9", "192.0.2.1",
		"192.31.196.1", "192.52.193.1", "192.88.99.1", "192.168.1.1", "192.175.48.1",
		"198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::127.0.0.1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b:1::a00:1", "100::1", "100:0:0:1::1",
		"2001::1", "2001:1::1", "2001:2::1", "2001:20::1", "2001:db8::1", "2002:7f00:1::1",
		"2620:4f:8000::1", "3fff::1", "5f00::1", "fc00::1", "fd00::1", "fe80::1", "fe80::1%eth0", "ff02::1",
	}
	for _, value := range blocked {
		t.Run(value, func(t *testing.T) {
			if publicAddress(netip.MustParseAddr(value)) {
				t.Fatal("special-use destination allowed")
			}
		})
	}
	if publicAddress(netip.Addr{}) {
		t.Fatal("invalid address allowed")
	}
}

func TestParseURL(t *testing.T) {
	t.Parallel()
	tests := []struct{ input, want string }{
		{
			input: "https://example.com/path?key=value#section",
			want:  "https://example.com/path?key=value",
		},
		{
			input: "http://example.com:80/",
			want:  "http://example.com:80/",
		},
		{
			input: "https://example.com:443/",
			want:  "https://example.com:443/",
		},
		{
			input: "https://пример.рф/путь",
			want:  "https://xn--e1afmkfd.xn--p1ai/%D0%BF%D1%83%D1%82%D1%8C",
		},
		{
			input: "https://[2606:4700:4700::1111]/",
			want:  "https://[2606:4700:4700::1111]/",
		},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			target, err := parseURL(tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if target.String() != tt.want {
				t.Fatalf("got %q, want %q", target.String(), tt.want)
			}
		})
	}
	invalid := []string{
		"",
		"/relative",
		"file:///etc/passwd",
		"ftp://example.com",
		"http:example.com",
		"http:///path",
		"https://user:secret@example.com",
		"https://example.com:",
		"https://example.com:8080",
		"http://example.com:443",
		"https://example.com:80",
		"https://example.com:abc",
		"http://[fe80::1%25eth0]",
		"https://exa mple.com",
		"https://example.com/\n",
		"https://example.com/\xff",
	}
	for _, input := range invalid {
		t.Run(input, func(t *testing.T) { _, err := parseURL(input); requireCode(t, err, domain.ErrorInvalidURL, false) })
	}
	for _, input := range []string{
		"http://127.0.0.1",
		"http://[::1]",
		"http://[::ffff:127.0.0.1]",
		"http://169.254.169.254",
	} {
		t.Run(input, func(t *testing.T) {
			_, err := parseURL(input)
			requireCode(t, err, domain.ErrorBlockedDestination, false)
		})
	}
}

func TestSafeDialRejectsMixedAnswersBeforeConnecting(t *testing.T) {
	t.Parallel()
	for _, addresses := range [][]netip.Addr{
		{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("10.0.0.1")},
		{netip.MustParseAddr("::ffff:127.0.0.1"), netip.MustParseAddr("8.8.8.8")},
		{netip.Addr{}},
	} {
		called := false
		guarded := safeDial(func(context.Context, string, string) ([]netip.Addr, error) { return addresses, nil },
			func(context.Context, string, string) (net.Conn, error) {
				called = true
				return nil, errors.New("unexpected dial")
			})
		_, err := guarded(t.Context(), "tcp", "example.com:80")
		requireCode(t, err, domain.ErrorBlockedDestination, false)
		if called {
			t.Fatal("opened connection before validating all DNS addresses")
		}
	}
}

func TestSafeDialPinsIPAndFallsBackWithinCheckedAnswer(t *testing.T) {
	t.Parallel()
	lookups := 0
	endpoints := []string{}
	connection, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	guarded := safeDial(func(_ context.Context, network, host string) ([]netip.Addr, error) {
		lookups++
		if network != "ip" || host != "example.com" {
			t.Fatal("unexpected resolver request")
		}
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}, nil
	}, func(_ context.Context, _, endpoint string) (net.Conn, error) {
		endpoints = append(endpoints, endpoint)
		if endpoint == "8.8.8.8:443" {
			return nil, errors.New("first address unavailable")
		}
		if endpoint != "1.1.1.1:443" {
			t.Fatal("dial attempted unchecked hostname or IP")
		}
		return connection, nil
	})
	got, err := guarded(t.Context(), "tcp", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = got.Close() }()
	if lookups != 1 || len(endpoints) != 2 {
		t.Fatalf("lookups=%d, endpoints=%v", lookups, endpoints)
	}
}

func TestSafeDialTriesNextAddressAfterConnectionTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	connection, peer := net.Pipe()
	defer func() { _ = connection.Close(); _ = peer.Close() }()
	endpoints := []string{}
	guarded := safeDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}, nil
	}, func(attempt context.Context, _, endpoint string) (net.Conn, error) {
		endpoints = append(endpoints, endpoint)
		if len(endpoints) == 1 {
			deadline, _ := attempt.Deadline()
			outer, _ := ctx.Deadline()
			if !deadline.Before(outer) {
				t.Fatal("first address received the entire fetch deadline")
			}
			<-attempt.Done()
			return nil, attempt.Err()
		}
		if attempt.Err() != nil || endpoint != "1.1.1.1:443" {
			t.Fatal("fallback lost its budget or vetted address", endpoint, attempt.Err())
		}
		return connection, nil
	})
	got, err := guarded(ctx, "tcp", "example.com:443")
	if err != nil || got != connection || len(endpoints) != 2 || ctx.Err() != nil {
		t.Fatal("reachable fallback was skipped", endpoints, err)
	}
}

func TestSafeDialCancellationStopsAddressFallback(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	guarded := safeDial(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")}, nil
	}, func(attempt context.Context, _, _ string) (net.Conn, error) {
		calls++
		cancel()
		return nil, attempt.Err()
	})
	_, err := guarded(ctx, "tcp", "example.com:443")
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal(calls, err)
	}
}
