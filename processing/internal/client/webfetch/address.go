package webfetch

import (
	"net"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/horizoonn/relay/processing/internal/domain"
)

var blockedIPv4 = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

var (
	publicIPv6  = netip.MustParsePrefix("2000::/3")
	blockedIPv6 = [...]netip.Prefix{
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("2620:4f:8000::/48"),
		netip.MustParsePrefix("3fff::/20"),
	}
)

func publicAddress(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	if address.Is4() {
		for _, prefix := range blockedIPv4 {
			if prefix.Contains(address) {
				return false
			}
		}
		return true
	}
	if !publicIPv6.Contains(address) {
		return false
	}
	for _, prefix := range blockedIPv6 {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

func parseURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > domain.MaxSourceURLBytes || !utf8.ValidString(raw) ||
		strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return nil, &FetchError{Code: domain.ErrorInvalidURL}
	}
	target, err := url.Parse(raw)
	if err != nil || target.Opaque != "" || target.User != nil || target.Host == "" ||
		(target.Scheme != "http" && target.Scheme != "https") {
		return nil, &FetchError{Code: domain.ErrorInvalidURL}
	}
	defaultPort := "80"
	if target.Scheme == "https" {
		defaultPort = "443"
	}
	if port := target.Port(); port != "" && port != defaultPort {
		return nil, &FetchError{Code: domain.ErrorInvalidURL}
	}
	if err := prepareHost(target); err != nil {
		return nil, err
	}
	target.Fragment, target.RawFragment = "", ""
	return target, nil
}

func prepareHost(target *url.URL) error {
	host := target.Hostname()
	if host == "" || strings.ContainsAny(host, "%\\") || strings.HasSuffix(target.Host, ":") {
		return &FetchError{Code: domain.ErrorInvalidURL}
	}
	if address, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !publicAddress(address) {
			return &FetchError{Code: domain.ErrorBlockedDestination}
		}
	} else {
		ascii, idnaErr := idna.Lookup.ToASCII(host)
		if idnaErr != nil || ascii == "" {
			return &FetchError{Code: domain.ErrorInvalidURL}
		}
		if target.Port() != "" {
			target.Host = net.JoinHostPort(ascii, target.Port())
		} else {
			target.Host = ascii
		}
	}
	return nil
}
