package config

import (
	"errors"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

const (
	maxKafkaBrokers     = 10
	maxShutdownTimeout  = 30 * time.Second
	minSigningKeyLength = 32
)

type Config struct {
	CursorSigningKey     string   `env:"CURSOR_SIGNING_KEY,required,notEmpty"`
	KafkaBrokers         []string `env:"KAFKA_BROKERS" envSeparator:","`
	Log                  logger.Config
	Postgres             postgres.Config
	Address              string            `env:"HTTP_ADDR" envDefault:":8080"`
	MetricsAddress       string            `env:"METRICS_ADDR"`
	HistoryRetention     time.Duration     `env:"HISTORY_RETENTION" envDefault:"0s"`
	ShutdownTimeout      time.Duration     `env:"SHUTDOWN_TIMEOUT" envDefault:"5s"`
	Origin               string            `env:"ALLOWED_ORIGIN,required,notEmpty"`
	PublicKeys           map[string]string `env:"ACCESS_PUBLIC_KEY_FILES,required,notEmpty" envSeparator:"," envKeyValSeparator:"="`
	ContentAddress       string            `env:"CONTENT_GRPC_ADDR,required,notEmpty"`
	ContentToken         string            `env:"CONTENT_GRPC_TOKEN,required,notEmpty"`
	ContentCAFile        string            `env:"CONTENT_GRPC_CA_FILE"`
	ContentServerName    string            `env:"CONTENT_GRPC_SERVER_NAME"`
	ContentAllowInsecure bool              `env:"CONTENT_GRPC_ALLOW_INSECURE" envDefault:"false"`
}

func Load() (Config, error) {
	cfg := Config{Log: logger.Config{ServiceName: "delivery"}}
	if err := env.ParseWithOptions(&cfg, env.Options{Prefix: "DELIVERY_"}); err != nil {
		return Config{}, errors.New("invalid Delivery environment")
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if c.HistoryRetention != 0 && c.HistoryRetention < domain.ReceiptLifetime {
		return errors.New("delivery history retention must be zero or at least the send receipt lifetime")
	}
	if err := c.Postgres.Validate(); err != nil {
		return err
	}
	if err := configval.ListenAddr(c.Address); err != nil {
		return errors.New("invalid Delivery listen address")
	}
	if c.MetricsAddress != "" {
		if err := configval.ListenAddr(c.MetricsAddress); err != nil {
			return errors.New("invalid Delivery metrics address")
		}
	}
	if c.ShutdownTimeout <= 0 || c.ShutdownTimeout > maxShutdownTimeout {
		return errors.New("DELIVERY_SHUTDOWN_TIMEOUT must be between 1ns and 30s")
	}
	if len(c.CursorSigningKey) < minSigningKeyLength {
		return errors.New("DELIVERY_CURSOR_SIGNING_KEY must contain at least 32 bytes")
	}
	if err := configval.HTTPSOrigin(c.Origin); err != nil {
		return errors.New("delivery requires an exact HTTPS origin")
	}
	if err := validatePublicKeys(c.PublicKeys); err != nil {
		return err
	}
	if err := configval.ListenAddr(c.ContentAddress); err != nil {
		return errors.New("invalid Delivery Content gRPC address")
	}
	if err := configval.ServiceToken(c.ContentToken); err != nil {
		return errors.New("invalid Delivery Content credential")
	}
	if err := validateContentTLS(c.ContentAllowInsecure, c.ContentCAFile, c.ContentServerName); err != nil {
		return err
	}
	return validateKafkaBrokers(c.KafkaBrokers)
}

func validatePublicKeys(keys map[string]string) error {
	if err := configval.PublicKeyFiles(keys); err != nil {
		return err
	}
	for _, path := range keys {
		if strings.TrimSpace(path) == "" {
			return errors.New("invalid Delivery access public key entry")
		}
	}
	return nil
}

func validateContentTLS(allowInsecure bool, caFile, serverName string) error {
	if allowInsecure && (caFile != "" || serverName != "") {
		return errors.New("DELIVERY_CONTENT_GRPC_ALLOW_INSECURE cannot be combined with CA file or server name")
	}
	if !allowInsecure && serverName == "" {
		return errors.New("DELIVERY_CONTENT_GRPC_SERVER_NAME is required when TLS is enabled")
	}
	return nil
}

func validateKafkaBrokers(brokers []string) error {
	if len(brokers) > maxKafkaBrokers {
		return errors.New("too many Kafka broker addresses")
	}
	for _, broker := range brokers {
		if strings.TrimSpace(broker) != broker || configval.HostPort(broker) != nil {
			return errors.New("invalid Kafka broker address")
		}
	}
	return nil
}
