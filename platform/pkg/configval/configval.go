package configval

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

func ListenAddr(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return errors.New("must contain a numeric port")
	}
	return nil
}

func HostPort(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return errors.New("must contain host and port")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return errors.New("must contain a port between 1 and 65535")
	}
	return nil
}

func HostPorts(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("address list must not be empty")
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		addr := strings.TrimSpace(part)
		if err := HostPort(addr); err != nil {
			return nil, fmt.Errorf("invalid endpoint %q: %w", addr, err)
		}
		out = append(out, addr)
	}
	return out, nil
}

func HTTPSOrigin(raw string) error {
	origin, err := url.Parse(raw)
	if err != nil || origin == nil ||
		origin.Scheme != "https" ||
		origin.Hostname() == "" ||
		origin.User != nil ||
		origin.Path != "" ||
		origin.RawQuery != "" ||
		origin.ForceQuery ||
		origin.Fragment != "" ||
		origin.Opaque != "" ||
		origin.String() != raw {
		return errors.New("must be an HTTPS origin")
	}
	return nil
}

func ServiceToken(token string) error {
	if len(token) < 32 || len(token) > 512 {
		return errors.New("token must contain 32 to 512 printable ASCII bytes")
	}
	for i := range len(token) {
		if token[i] < 0x21 || token[i] > 0x7e {
			return errors.New("token must contain 32 to 512 printable ASCII bytes")
		}
	}
	return nil
}

func PublicKeyFiles(files map[string]string) error {
	if len(files) == 0 || len(files) > 8 {
		return errors.New("requires one to eight public keys")
	}
	for id, path := range files {
		if id == "" || len(id) > 64 || path == "" {
			return errors.New("public keys require key IDs and file paths")
		}
	}
	return nil
}
