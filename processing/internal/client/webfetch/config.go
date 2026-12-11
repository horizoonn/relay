package webfetch

import (
	"errors"
	"time"
)

const (
	maxHTMLBytes   int64 = 4 << 20
	maxHeaderBytes int64 = 64 << 10
	maxRedirects         = 3
	maxRetryAfter        = 5 * time.Minute
)

type Config struct {
	Timeout         time.Duration
	MaxHeaderBytes  int64
	MaxEncodedBytes int64
	MaxDecodedBytes int64
	MaxUTF8Bytes    int64
	Concurrency     int
}

func DefaultConfig() Config {
	return Config{
		Timeout:         10 * time.Second,
		MaxHeaderBytes:  maxHeaderBytes,
		MaxEncodedBytes: maxHTMLBytes,
		MaxDecodedBytes: maxHTMLBytes,
		MaxUTF8Bytes:    maxHTMLBytes,
		Concurrency:     4,
	}
}

func (c Config) Validate() error {
	if c.Timeout <= 0 || c.Timeout > 10*time.Second ||
		c.MaxHeaderBytes <= 0 || c.MaxHeaderBytes > maxHeaderBytes ||
		c.MaxEncodedBytes <= 0 || c.MaxEncodedBytes > maxHTMLBytes ||
		c.MaxDecodedBytes <= 0 || c.MaxDecodedBytes > maxHTMLBytes ||
		c.MaxUTF8Bytes <= 0 || c.MaxUTF8Bytes > maxHTMLBytes ||
		c.Concurrency <= 0 || c.Concurrency > 4 {
		return errors.New("invalid HTTP fetch limits")
	}
	return nil
}
