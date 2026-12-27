package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/ratelimit"

	contentlimit "github.com/horizoonn/relay/content/internal/ratelimit"
)

func (c Config) Validate() error {
	if err := c.Outbox.validate(); err != nil {
		return err
	}
	if c.Outbox.Enabled && c.Postgres.MaxConns < 2 {
		return errors.New("outbox requires at least two PostgreSQL connections")
	}
	if err := c.GRPC.validate(); err != nil {
		return fmt.Errorf("validate gRPC config: %w", err)
	}
	if err := c.HTTP.validate(); err != nil {
		return fmt.Errorf("validate HTTP config: %w", err)
	}
	if c.App.ShutdownTimeout <= 0 || c.App.ShutdownTimeout > 2*time.Minute {
		return errors.New("CONTENT_SHUTDOWN_TIMEOUT must be positive and at most 2m")
	}
	if err := c.Postgres.Validate(); err != nil {
		return fmt.Errorf("validate PostgreSQL config: %w", err)
	}
	if err := c.Redis.Validate(); err != nil {
		return fmt.Errorf("validate Redis config: %w", err)
	}
	if _, err := c.RateLimit.Rules(); err != nil {
		return fmt.Errorf("validate rate limit config: %w", err)
	}
	if err := configval.PublicKeyFiles(c.Access.PublicKeyFiles); err != nil {
		return fmt.Errorf("validate access verification config: %w", err)
	}
	return nil
}

func (c HTTPConfig) validate() error {
	if err := configval.ListenAddr(c.Address); err != nil {
		return fmt.Errorf("CONTENT_HTTP_ADDR: %w", err)
	}
	if c.MetricsAddress != "" {
		if err := configval.ListenAddr(c.MetricsAddress); err != nil {
			return fmt.Errorf("CONTENT_METRICS_ADDR: %w", err)
		}
	}
	if err := configval.HTTPSOrigin(c.AllowedOrigin); err != nil {
		return fmt.Errorf("CONTENT_ALLOWED_ORIGIN: %w", err)
	}
	if len(c.CursorKey) < 32 {
		return errors.New("CONTENT_CURSOR_SIGNING_KEY must contain at least 32 bytes")
	}
	return nil
}

func (c GRPCServerConfig) validate() error {
	if !c.Enabled() {
		if c.AllowInsecure || c.CertFile != "" || c.KeyFile != "" || c.ProcessingToken != "" || c.DeliveryToken != "" {
			return errors.New("disabled gRPC server must not configure credentials or TLS settings")
		}
		return nil
	}
	if err := configval.ListenAddr(c.Address); err != nil {
		return fmt.Errorf("gRPC listen address: %w", err)
	}
	if c.RequestTimeout <= 0 || c.RequestTimeout > 15*time.Second {
		return errors.New("gRPC request timeout must be positive and at most 15s")
	}
	if err := validateGRPCTLS(c.AllowInsecure, c.CertFile, c.KeyFile); err != nil {
		return err
	}
	if err := validateGRPCServiceToken("processing", c.ProcessingEnabled, c.ProcessingToken); err != nil {
		return err
	}
	if err := validateGRPCServiceToken("delivery", c.DeliveryEnabled, c.DeliveryToken); err != nil {
		return err
	}
	if c.ProcessingEnabled && c.DeliveryEnabled && c.ProcessingToken == c.DeliveryToken {
		return errors.New("processing and delivery gRPC tokens must differ")
	}
	return nil
}

func validateGRPCTLS(allowInsecure bool, certFile, keyFile string) error {
	if allowInsecure {
		if certFile != "" || keyFile != "" {
			return errors.New("development plaintext cannot also specify gRPC TLS files")
		}
		return nil
	}
	if certFile == "" || keyFile == "" {
		return errors.New("gRPC requires TLS cert/key or explicit development plaintext")
	}
	return nil
}

func validateGRPCServiceToken(name string, enabled bool, token string) error {
	if !enabled {
		if token != "" {
			return fmt.Errorf("disabled %s gRPC service must not configure a token", name)
		}
		return nil
	}
	if err := configval.ServiceToken(token); err != nil {
		return fmt.Errorf("%s gRPC service token: %w", name, err)
	}
	return nil
}

func (c OutboxConfig) validate() error {
	if c.RepublishEnabled && !c.Enabled {
		return errors.New("pending republish requires the Content Outbox publisher")
	}
	if !c.Enabled {
		return nil
	}
	if err := configval.KafkaBrokers(c.Brokers, true); err != nil {
		return fmt.Errorf("CONTENT_KAFKA_BROKERS: %w", err)
	}
	return nil
}

func (c RateLimitConfig) Rules() (map[contentlimit.Scope]ratelimit.Rule, error) {
	if len(c.Key) < 32 {
		return nil, errors.New("CONTENT_RATE_LIMIT_KEY must contain at least 32 bytes")
	}
	values := map[contentlimit.Scope]string{
		contentlimit.Capture: c.Capture,
		contentlimit.Write:   c.Write,
		contentlimit.Read:    c.Read,
		contentlimit.Search:  c.Search,
	}
	rules := make(map[contentlimit.Scope]ratelimit.Rule, len(values))
	for scope, value := range values {
		rule, err := ratelimit.ParseRule(value)
		if err != nil {
			return nil, fmt.Errorf("rate limit %s: %w", scope, err)
		}
		rules[scope] = rule
	}
	return rules, nil
}
