package config

import (
	"strings"
	"testing"
	"time"
	"uuid"
)

func TestLoadRequiresBrokersAndDoesNotExposeValues(t *testing.T) {
	t.Setenv("PROCESSING_DB", "relay_processing")
	t.Setenv("PROCESSING_APP_USER", "processing_app")
	t.Setenv("PROCESSING_APP_PASSWORD", "test-only-password")
	t.Setenv("PROCESSING_KAFKA_BROKERS", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing brokers")
	}
	t.Setenv("PROCESSING_KAFKA_BROKERS", "private-password@kafka:9092")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatal("credential leaked")
	}
	t.Setenv("PROCESSING_KAFKA_BROKERS", "kafka:29092,[::1]:9092")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Brokers) != 2 || cfg.Log.ServiceName != "processing" {
		t.Fatal("wrong runtime defaults")
	}
	for _, address := range []string{"missing-port", ":65536", ":private-password"} {
		t.Setenv("PROCESSING_HTTP_ADDR", address)
		if _, err := Load(); err == nil || strings.Contains(err.Error(), "private-password") {
			t.Fatal("invalid HTTP address accepted or exposed")
		}
	}
	t.Setenv("PROCESSING_HTTP_ADDR", "127.0.0.1:0")
	if _, err := Load(); err != nil {
		t.Fatal("ephemeral test listener rejected", err)
	}
	t.Setenv("PROCESSING_DB_PORT", "private-password")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatal("decoder value leaked")
	}
}

func TestWorkerConfigurationIsExplicit(t *testing.T) {
	if err := (WorkersConfig{}).validate(); err != nil {
		t.Fatal(err)
	}
	if err := (WorkersConfig{Enabled: true}).validate(); err == nil {
		t.Fatal("workers enabled without service credentials")
	}
	cfg := WorkersConfig{
		Enabled:        true,
		ContentAddress: "content:9090",
		ContentToken:   uuid.New().String(),
		ContentTimeout: time.Second,
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	cfg.ContentAllowInsecure = true
	cfg.ContentCAFile = "/ca.pem"
	if err := cfg.validate(); err == nil {
		t.Fatal("insecure workers accepted TLS settings")
	}
}

func TestWorkerCredentialsMatchContentTokenPolicy(t *testing.T) {
	for _, token := range []string{
		strings.Repeat("a", 513),
		strings.Repeat("a", 31) + " ",
		strings.Repeat("a", 31) + "é",
		strings.Repeat("a", 31) + "\t",
	} {
		cfg := WorkersConfig{
			Enabled:        true,
			ContentAddress: "content:9090",
			ContentToken:   token,
			ContentTimeout: time.Second,
		}
		if cfg.validate() == nil {
			t.Fatal("invalid service token accepted")
		}
	}
}

func TestReconciliationCanRunWithoutExtractionWorkers(t *testing.T) {
	cfg := WorkersConfig{
		ReconciliationEnabled: true,
		ContentAddress:        "content:9090",
		ContentToken:          uuid.New().String(),
		ContentTimeout:        time.Second,
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	cfg.ContentToken = ""
	if cfg.validate() == nil {
		t.Fatal("reconciliation accepted missing service credentials")
	}
}
