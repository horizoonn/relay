package app

import (
	"context"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/ratelimit"

	"github.com/horizoonn/relay/identity/internal/config"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
)

func newRedisLimiter(
	ctx context.Context,
	cfg config.RedisConfig,
	policies config.RateLimitConfig,
	log *zap.Logger,
) (*redis.Client, *identitylimit.Limiter, error) {
	return ratelimit.InitPolicyLimiter(
		ctx,
		cfg,
		"Redis startup ping failed; sensitive operations require Redis",
		policies.Rules,
		func(client *redis.Client, rules map[identitylimit.Scope]ratelimit.Rule) (*identitylimit.Limiter, error) {
			return identitylimit.NewLimiter(client, []byte(policies.Key), cfg.Timeout, rules, log)
		},
		log,
	)
}
