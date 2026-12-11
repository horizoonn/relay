package config

import (
	"strings"
	"testing"
	"time"
)

func TestProcessingGRPCConfigPolicy(t *testing.T) {
	t.Parallel()
	valid := GRPCServerConfig{
		Enabled:        true,
		Address:        "127.0.0.1:0",
		Token:          strings.Repeat("t", 32),
		AllowInsecure:  true,
		RequestTimeout: time.Second,
	}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*GRPCServerConfig){
		func(c *GRPCServerConfig) { c.Token = "" },
		func(c *GRPCServerConfig) { c.Token += "\n" },
		func(c *GRPCServerConfig) { c.Address = "localhost:invalid" },
		func(c *GRPCServerConfig) { c.AllowInsecure = false },
		func(c *GRPCServerConfig) { c.CertFile = "cert.pem" },
		func(c *GRPCServerConfig) { c.RequestTimeout = 0 },
		func(c *GRPCServerConfig) { c.RequestTimeout = time.Minute },
	} {
		cfg := valid
		change(&cfg)
		if err := cfg.validate(); err == nil {
			t.Fatal("invalid processing gRPC config accepted")
		}
		cfg.Enabled = false
		if err := cfg.validate(); err != nil {
			t.Fatal("disabled listener required unused credentials", err)
		}
	}
	secure := valid
	secure.AllowInsecure = false
	secure.CertFile, secure.KeyFile = "cert.pem", "key.pem"
	if err := secure.validate(); err != nil {
		t.Fatal("TLS configuration rejected", err)
	}
}
