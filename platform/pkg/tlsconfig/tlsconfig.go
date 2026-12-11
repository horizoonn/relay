package tlsconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

func LoadServer(certFile, keyFile string, allowInsecure bool) (*tls.Config, bool, error) {
	if certFile == "" && keyFile == "" {
		if allowInsecure {
			return nil, false, nil
		}
		return nil, false, errors.New("TLS certificate and key files are required")
	}
	if certFile == "" || keyFile == "" {
		return nil, false, errors.New("TLS certificate and key files must both be configured")
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, false, fmt.Errorf("load TLS key pair: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
	}, true, nil
}

func LoadClient(caFile, serverName string, allowInsecure bool) (*tls.Config, bool, error) {
	if caFile == "" {
		if allowInsecure {
			return nil, false, nil
		}
		return &tls.Config{
			MinVersion: tls.VersionTLS13,
			ServerName: serverName,
		}, true, nil
	}
	pemBytes, err := os.ReadFile(caFile) //nolint:gosec // Operator-configured CA certificate path.
	if err != nil {
		return nil, false, fmt.Errorf("read TLS CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, false, errors.New("parse TLS CA file: no valid certificates")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    roots,
		ServerName: serverName,
	}, true, nil
}
