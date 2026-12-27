package config

import (
	"strings"
	"testing"
)

func setBaseDeliveryEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DELIVERY_CURSOR_SIGNING_KEY", strings.Repeat("k", 32))
	t.Setenv("DELIVERY_ALLOWED_ORIGIN", "https://localhost")
	t.Setenv("DELIVERY_ACCESS_PUBLIC_KEY_FILES", "local-1=/tmp/key.pem")
	t.Setenv("DELIVERY_CONTENT_GRPC_ADDR", "content:9090")
	t.Setenv("DELIVERY_CONTENT_GRPC_TOKEN", strings.Repeat("t", 32))
	t.Setenv("DELIVERY_CONTENT_GRPC_ALLOW_INSECURE", "false")
	t.Setenv("DELIVERY_CONTENT_GRPC_SERVER_NAME", "content")
	t.Setenv("DELIVERY_CONTENT_GRPC_CA_FILE", "")
	t.Setenv("DELIVERY_DB_HOST", "localhost")
	t.Setenv("DELIVERY_DB_PORT", "5432")
	t.Setenv("DELIVERY_DB", "relay_delivery")
	t.Setenv("DELIVERY_APP_USER", "delivery_app")
	t.Setenv("DELIVERY_APP_PASSWORD", "secret")
}

func TestLoadTLSValidation(t *testing.T) {
	cases := []struct {
		name      string
		insecure  string
		caFile    string
		server    string
		wantError bool
	}{
		{
			name:     "verified TLS with server name",
			insecure: "false",
			server:   "content",
		},
		{
			name:     "verified TLS with CA and server name",
			insecure: "false",
			caFile:   "/etc/ca.pem",
			server:   "content",
		},
		{
			name:     "explicit plaintext",
			insecure: "true",
		},
		{
			name:      "TLS without server name",
			insecure:  "false",
			wantError: true,
		},
		{
			name:      "insecure combined with server name",
			insecure:  "true",
			server:    "content",
			wantError: true,
		},
		{
			name:      "insecure combined with CA file",
			insecure:  "true",
			caFile:    "/etc/ca.pem",
			wantError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setBaseDeliveryEnv(t)
			t.Setenv("DELIVERY_CONTENT_GRPC_ALLOW_INSECURE", tc.insecure)
			t.Setenv("DELIVERY_CONTENT_GRPC_CA_FILE", tc.caFile)
			t.Setenv("DELIVERY_CONTENT_GRPC_SERVER_NAME", tc.server)

			_, err := Load()
			if tc.wantError && err == nil {
				t.Fatal("Load() = nil, want error")
			}
			if !tc.wantError && err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
		})
	}
}

func TestConfigValidateFields(t *testing.T) {
	cases := []struct {
		name   string
		envKey string
		envVal string
	}{
		{
			name:   "invalid http addr",
			envKey: "DELIVERY_HTTP_ADDR",
			envVal: "not-a-host-port",
		},
		{
			name:   "invalid metrics addr",
			envKey: "DELIVERY_METRICS_ADDR",
			envVal: "not-a-host-port",
		},
		{
			name:   "invalid shutdown timeout",
			envKey: "DELIVERY_SHUTDOWN_TIMEOUT",
			envVal: "45s",
		},
		{
			name:   "invalid kafka broker",
			envKey: "DELIVERY_KAFKA_BROKERS",
			envVal: "kafka-no-port",
		},
		{
			name:   "zero kafka broker port",
			envKey: "DELIVERY_KAFKA_BROKERS",
			envVal: "kafka:0",
		},
		{
			name:   "invalid db sslmode",
			envKey: "DELIVERY_DB_SSLMODE",
			envVal: "bogus",
		},
		{
			name:   "empty key path",
			envKey: "DELIVERY_ACCESS_PUBLIC_KEY_FILES",
			envVal: "k1= ",
		},
		{
			name:   "content grpc addr missing host",
			envKey: "DELIVERY_CONTENT_GRPC_ADDR",
			envVal: ":9090",
		},
		{
			name:   "content grpc addr port zero",
			envKey: "DELIVERY_CONTENT_GRPC_ADDR",
			envVal: "content:0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setBaseDeliveryEnv(t)
			t.Setenv(tc.envKey, tc.envVal)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() succeeded for %s=%q, want error", tc.envKey, tc.envVal)
			}
		})
	}
}
