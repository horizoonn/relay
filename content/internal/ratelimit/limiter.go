package ratelimit

import (
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	platformlimit "github.com/horizoonn/relay/platform/pkg/ratelimit"
)

type Scope string

const (
	Capture Scope = "capture-user"
	Write   Scope = "write-user"
	Read    Scope = "read-user"
	Search  Scope = "search-user"
)

type Limiter = platformlimit.PolicyLimiter[Scope]

func NewLimiter(
	client *redis.Client,
	key []byte,
	timeout time.Duration,
	rules map[Scope]platformlimit.Rule,
	log *zap.Logger,
) (*Limiter, error) {
	return platformlimit.NewPolicyLimiter(
		client,
		"content:v1",
		key,
		timeout,
		[]Scope{Capture, Write, Read, Search},
		rules,
		map[Scope]*rate.Limiter{
			Capture: rate.NewLimiter(5, 10),
			Write:   rate.NewLimiter(10, 20),
			Read:    rate.NewLimiter(50, 100),
			Search:  rate.NewLimiter(5, 10),
		},
		log,
	)
}
