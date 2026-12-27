package app

import (
	"context"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/ratelimit"

	"github.com/horizoonn/relay/content/internal/config"
	contentlimit "github.com/horizoonn/relay/content/internal/ratelimit"
)

func newRedisLimiter(
	ctx context.Context,
	cfg config.RedisConfig,
	policies config.RateLimitConfig,
	log *zap.Logger,
) (*redis.Client, *contentlimit.Limiter, error) {
	return ratelimit.InitPolicyLimiter(
		ctx,
		cfg,
		"Redis startup ping failed; Content can use local rate limits",
		policies.Rules,
		func(client *redis.Client, rules map[contentlimit.Scope]ratelimit.Rule) (*contentlimit.Limiter, error) {
			return contentlimit.NewLimiter(client, []byte(policies.Key), cfg.Timeout, rules, log)
		},
		log,
	)
}
