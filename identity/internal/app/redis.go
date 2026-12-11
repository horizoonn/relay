package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	platformredis "github.com/horizoonn/relay/platform/pkg/redis"

	"github.com/horizoonn/relay/identity/internal/config"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
)

func newRedisLimiter(
	ctx context.Context,
	cfg config.RedisConfig,
	policies config.RateLimitConfig,
	log *zap.Logger,
) (*redis.Client, *identitylimit.Limiter, error) {
	client, err := platformredis.ConnectAndPing(
		ctx,
		cfg,
		log,
		"Redis startup ping failed; sensitive operations require Redis",
	)
	if err != nil {
		return nil, nil, err
	}
	rules, err := policies.Rules()
	if err != nil {
		err = fmt.Errorf("configure rate limit rules: %w", err)
		if closeErr := client.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Redis after initialization failure: %w", closeErr))
		}
		return nil, nil, err
	}
	limiter, err := identitylimit.NewLimiter(client, []byte(policies.Key), cfg.Timeout, rules, log)
	if err != nil {
		err = fmt.Errorf("create Identity rate limiter: %w", err)
		if closeErr := client.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Redis after initialization failure: %w", closeErr))
		}
		return nil, nil, err
	}
	return client, limiter, nil
}
