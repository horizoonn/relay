package config

import (
	"errors"
	"net"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/platform/pkg/postgres"
)

type Config struct {
	HTTPAddress      string `env:"HTTP_ADDR" envDefault:":8081"`
	RetentionEnabled bool   `env:"RETENTION_ENABLED" envDefault:"false"`
	Workers          WorkersConfig
	Log              logger.Config
	Postgres         postgres.Config
	Brokers          []string `env:"KAFKA_BROKERS,required,notEmpty" envSeparator:","`
}

type WorkersConfig struct {
	ReconciliationEnabled bool          `env:"RECONCILIATION_ENABLED" envDefault:"false"`
	Enabled               bool          `env:"WORKERS_ENABLED" envDefault:"false"`
	ContentAddress        string        `env:"CONTENT_GRPC_ADDR" envDefault:"content:9090"`
	ContentToken          string        `env:"CONTENT_GRPC_TOKEN"`
	ContentAllowInsecure  bool          `env:"CONTENT_GRPC_ALLOW_INSECURE" envDefault:"false"`
	ContentCAFile         string        `env:"CONTENT_GRPC_CA_FILE"`
	ContentServerName     string        `env:"CONTENT_GRPC_SERVER_NAME"`
	ContentTimeout        time.Duration `env:"CONTENT_GRPC_TIMEOUT" envDefault:"5s"`
}

func Load() (Config, error) {
	cfg := Config{Log: logger.Config{ServiceName: "processing"}}
	// Configuration errors are deliberately fixed text: env decoder errors may
	// otherwise echo an invalid value that contains a credential.
	if err := env.ParseWithOptions(&cfg, env.Options{Prefix: "PROCESSING_"}); err != nil {
		return Config{}, errors.New("invalid Processing environment")
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if err := configval.ListenAddr(c.HTTPAddress); err != nil {
		return errors.New("PROCESSING_HTTP_ADDR requires a host and numeric port")
	}
	if err := c.Workers.validate(); err != nil {
		return err
	}
	if err := c.Postgres.Validate(); err != nil {
		return err
	}
	if len(c.Brokers) == 0 || len(c.Brokers) > 10 {
		return errors.New("PROCESSING_KAFKA_BROKERS requires one to ten broker addresses")
	}
	brokers, err := configval.HostPorts(strings.Join(c.Brokers, ","))
	if err != nil {
		return errors.New("PROCESSING_KAFKA_BROKERS requires host:port addresses")
	}
	for _, b := range brokers {
		host, _, splitErr := net.SplitHostPort(b)
		if splitErr != nil || strings.ContainsAny(host, " /@\\\t\r\n") {
			return errors.New("PROCESSING_KAFKA_BROKERS requires host:port addresses")
		}
	}
	return nil
}

func (c WorkersConfig) validate() error {
	if !c.Enabled && !c.ReconciliationEnabled {
		return nil
	}
	if configval.HostPort(c.ContentAddress) != nil ||
		configval.ServiceToken(c.ContentToken) != nil ||
		c.ContentTimeout <= 0 ||
		c.ContentTimeout > 5*time.Second {
		return errors.New("invalid Processing worker Content configuration")
	}
	if c.ContentAllowInsecure && (c.ContentCAFile != "" || c.ContentServerName != "") {
		return errors.New("insecure Content transport cannot configure TLS settings")
	}
	return nil
}
