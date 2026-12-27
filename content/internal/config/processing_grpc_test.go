package config

import (
	"strings"
	"testing"
	"time"
)

func TestGRPCConfigPolicy(t *testing.T) {
	t.Parallel()
	if err := (GRPCServerConfig{Address: ":9090", RequestTimeout: 5 * time.Second}).validate(); err != nil {
		t.Fatalf("clean disabled config rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		cfg  GRPCServerConfig
	}{
		{
			name: "disabled with allow insecure",
			cfg:  GRPCServerConfig{AllowInsecure: true},
		},
		{
			name: "disabled with cert file",
			cfg:  GRPCServerConfig{CertFile: "cert.pem"},
		},
		{
			name: "disabled with key file",
			cfg:  GRPCServerConfig{KeyFile: "key.pem"},
		},
		{
			name: "disabled with processing token",
			cfg:  GRPCServerConfig{ProcessingToken: strings.Repeat("p", 32)},
		},
		{
			name: "disabled with delivery token",
			cfg:  GRPCServerConfig{DeliveryToken: strings.Repeat("d", 32)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.validate(); err == nil {
				t.Fatal("disabled gRPC config with stray settings accepted")
			}
		})
	}

	valid := GRPCServerConfig{
		Address:           "127.0.0.1:0",
		AllowInsecure:     true,
		RequestTimeout:    time.Second,
		ProcessingEnabled: true,
		ProcessingToken:   strings.Repeat("p", 32),
	}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*GRPCServerConfig){
		func(c *GRPCServerConfig) { c.ProcessingToken = "" },
		func(c *GRPCServerConfig) { c.ProcessingToken += "\n" },
		func(c *GRPCServerConfig) { c.DeliveryToken = strings.Repeat("d", 32) },
		func(c *GRPCServerConfig) { c.Address = "localhost:invalid" },
		func(c *GRPCServerConfig) { c.AllowInsecure = false },
		func(c *GRPCServerConfig) { c.CertFile = "cert.pem" },
		func(c *GRPCServerConfig) { c.RequestTimeout = 0 },
		func(c *GRPCServerConfig) { c.RequestTimeout = time.Minute },
	} {
		cfg := valid
		change(&cfg)
		if err := cfg.validate(); err == nil {
			t.Fatal("invalid gRPC config accepted")
		}
	}

	deliveryOnly := GRPCServerConfig{
		Address:         "127.0.0.1:0",
		AllowInsecure:   true,
		RequestTimeout:  time.Second,
		DeliveryEnabled: true,
		DeliveryToken:   strings.Repeat("d", 32),
	}
	if err := deliveryOnly.validate(); err != nil {
		t.Fatalf("valid delivery-only config rejected: %v", err)
	}
	strayProcessing := deliveryOnly
	strayProcessing.ProcessingToken = strings.Repeat("p", 32)
	if err := strayProcessing.validate(); err == nil {
		t.Fatal("delivery-only config with stray processing token accepted")
	}

	both := valid
	both.AllowInsecure = false
	both.CertFile, both.KeyFile = "cert.pem", "key.pem"
	both.DeliveryEnabled = true
	both.DeliveryToken = strings.Repeat("d", 32)
	if err := both.validate(); err != nil {
		t.Fatalf("TLS multi-service configuration rejected: %v", err)
	}
	missingDeliveryToken := both
	missingDeliveryToken.DeliveryToken = ""
	if err := missingDeliveryToken.validate(); err == nil {
		t.Fatal("enabled delivery service without token accepted")
	}
}
