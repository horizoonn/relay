package configval

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const maxKafkaBrokers = 10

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

func KafkaBrokers(brokers []string, required bool) error {
	if required && len(brokers) == 0 {
		return errors.New("at least one Kafka broker address is required")
	}
	if len(brokers) > maxKafkaBrokers {
		return errors.New("at most ten Kafka broker addresses are allowed")
	}
	for _, broker := range brokers {
		if strings.ContainsAny(broker, " /@\\\t\r\n") || HostPort(broker) != nil {
			return errors.New("broker addresses must be host:port values")
		}
	}
	return nil
}

func HTTPSOrigin(raw string) error {
	origin, err := url.Parse(raw)
	if err != nil || origin == nil ||
		origin.Scheme != "https" ||
		origin.Hostname() == "" ||
		strings.HasSuffix(origin.Host, ":") ||
		strings.Contains(origin.Host, "*") ||
		origin.User != nil ||
		origin.Path != "" ||
		origin.RawQuery != "" ||
		origin.ForceQuery ||
		origin.Fragment != "" ||
		origin.Opaque != "" ||
		origin.String() != raw {
		return errors.New("must be an HTTPS origin")
	}
	if port := origin.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return errors.New("must be an HTTPS origin")
		}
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
