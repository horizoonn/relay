package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/platform/pkg/postgres"
	platformredis "github.com/horizoonn/relay/platform/pkg/redis"
)

type Config struct {
	ProcessingRetentionEnabled bool `env:"PROCESSING_RETENTION_ENABLED" envDefault:"false"`
	Outbox                     OutboxConfig
	ProcessingGRPC             GRPCServerConfig `envPrefix:"PROCESSING_GRPC_"`
	DeliveryGRPC               GRPCServerConfig `envPrefix:"DELIVERY_GRPC_"`
	Log                        logger.Config
	App                        AppConfig
	HTTP                       HTTPConfig
	Postgres                   PostgresConfig
	Access                     AccessConfig
	Redis                      RedisConfig
	RateLimit                  RateLimitConfig
}

type AppConfig struct {
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"30s"`
}

type HTTPConfig struct {
	Address        string `env:"HTTP_ADDR" envDefault:":8080"`
	MetricsAddress string `env:"METRICS_ADDR"`
	AllowedOrigin  string `env:"ALLOWED_ORIGIN,required,notEmpty"`
	CursorKey      string `env:"CURSOR_SIGNING_KEY,required,notEmpty"`
}

type GRPCServerConfig struct {
	Enabled        bool          `env:"ENABLED" envDefault:"false"`
	Address        string        `env:"ADDR"`
	Token          string        `env:"TOKEN"`
	AllowInsecure  bool          `env:"ALLOW_INSECURE" envDefault:"false"`
	CertFile       string        `env:"CERT_FILE"`
	KeyFile        string        `env:"KEY_FILE"`
	RequestTimeout time.Duration `env:"REQUEST_TIMEOUT" envDefault:"5s"`
}

type OutboxConfig struct {
	RepublishEnabled bool     `env:"OUTBOX_REPUBLISH_ENABLED" envDefault:"false"`
	Enabled          bool     `env:"OUTBOX_ENABLED" envDefault:"false"`
	Brokers          []string `env:"KAFKA_BROKERS" envSeparator:","`
}

type PostgresConfig = postgres.Config

type RedisConfig = platformredis.Config

type AccessConfig struct {
	PublicKeyFiles map[string]string `env:"ACCESS_PUBLIC_KEY_FILES,required,notEmpty" envSeparator:"," envKeyValSeparator:"="`
}

type RateLimitConfig struct {
	Key     string `env:"RATE_LIMIT_KEY,required,notEmpty"`
	Capture string `env:"RATE_CAPTURE_USER" envDefault:"30/1m/10"`
	Write   string `env:"RATE_WRITE_USER" envDefault:"60/1m/20"`
	Read    string `env:"RATE_READ_USER" envDefault:"300/1m/60"`
	Search  string `env:"RATE_SEARCH_USER" envDefault:"60/1m/10"`
}

func Load() (Config, error) {
	cfg := Config{
		ProcessingGRPC: GRPCServerConfig{Address: ":9090"},
		DeliveryGRPC:   GRPCServerConfig{Address: ":9091"},
		Log: logger.Config{
			ServiceName: "content",
		},
	}
	// Configuration errors are deliberately fixed text: env decoder errors may
	// otherwise echo an invalid value that contains a credential.
	if err := env.ParseWithOptions(&cfg, env.Options{
		Prefix: "CONTENT_",
	}); err != nil {
		return Config{}, errors.New("invalid Content environment")
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate Content config: %w", err)
	}
	return cfg, nil
}
