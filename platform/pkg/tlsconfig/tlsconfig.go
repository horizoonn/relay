package tlsconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

func LoadServer(certFile, keyFile string, allowInsecure bool) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		if allowInsecure {
			return nil, nil //nolint:nilnil // A nil *tls.Config represents explicit insecure plaintext transport.
		}
		return nil, errors.New("TLS certificate and key files are required")
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("TLS certificate and key files must both be configured")
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load TLS key pair: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
	}, nil
}

func LoadClient(caFile, serverName string, allowInsecure bool) (*tls.Config, error) {
	if caFile == "" {
		if allowInsecure {
			return nil, nil //nolint:nilnil // A nil *tls.Config represents explicit insecure plaintext transport.
		}
		return &tls.Config{
			MinVersion: tls.VersionTLS13,
			ServerName: serverName,
		}, nil
	}
	pemBytes, err := os.ReadFile(caFile) //nolint:gosec // Operator-configured CA certificate path.
	if err != nil {
		return nil, fmt.Errorf("read TLS CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, errors.New("parse TLS CA file: no valid certificates")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		ServerName: serverName,
	}, nil
}
