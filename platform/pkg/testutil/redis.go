package testutil

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func OpenRedis(t *testing.T, envVar string) *redis.Client {
	t.Helper()
	value := os.Getenv(envVar)
	if value == "" {
		t.Fatalf("%s is required", envVar)
	}
	var options *redis.Options
	if strings.Contains(value, "://") {
		var err error
		options, err = redis.ParseURL(value)
		if err != nil {
			t.Fatalf("parse %s: %v", envVar, err)
		}
	} else {
		options = &redis.Options{Addr: value}
	}
	options.MaxRetries = -1
	options.DialerRetries = 1
	options.DialTimeout = time.Second
	options.ReadTimeout = time.Second
	options.WriteTimeout = time.Second
	options.ContextTimeoutEnabled = true
	client := redis.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(t.Context()).Err(); err != nil {
		t.Fatalf("ping %s: %v", envVar, err)
	}
	return client
}
