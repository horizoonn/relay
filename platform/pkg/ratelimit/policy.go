package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	platformredis "github.com/horizoonn/relay/platform/pkg/redis"
)

type PolicyLimiter[Scope ~string] struct {
	remote    *redisLimiter
	rules     map[Scope]Rule
	fallbacks map[Scope]*rate.Limiter
	log       *zap.Logger
	outageLog *rate.Limiter
}

func InitPolicyLimiter[Scope ~string](
	ctx context.Context,
	cfg platformredis.Config,
	warnMessage string,
	loadRules func() (map[Scope]Rule, error),
	build func(*redis.Client, map[Scope]Rule) (*PolicyLimiter[Scope], error),
	log *zap.Logger,
) (*redis.Client, *PolicyLimiter[Scope], error) {
	rules, err := loadRules()
	if err != nil {
		return nil, nil, fmt.Errorf("configure rate limit rules: %w", err)
	}
	client, err := platformredis.ConnectAndPing(ctx, cfg, log, warnMessage)
	if err != nil {
		return nil, nil, err
	}
	limiter, err := build(client, rules)
	if err != nil {
		err = fmt.Errorf("create rate limiter: %w", err)
		if closeErr := client.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Redis after initialization failure: %w", closeErr))
		}
		return nil, nil, err
	}
	return client, limiter, nil
}

func NewPolicyLimiter[Scope ~string](
	client *redis.Client,
	namespace string,
	key []byte,
	timeout time.Duration,
	requiredScopes []Scope,
	rules map[Scope]Rule,
	fallbacks map[Scope]*rate.Limiter,
	log *zap.Logger,
) (*PolicyLimiter[Scope], error) {
	if log == nil {
		return nil, errors.New("rate limiter logger is required")
	}
	remote, err := newRedisLimiter(client, namespace, key, timeout)
	if err != nil {
		return nil, fmt.Errorf("initialize Redis rate limiter: %w", err)
	}
	validated := make(map[Scope]Rule, len(requiredScopes))
	for _, scope := range requiredScopes {
		rule, ok := rules[scope]
		if !ok {
			return nil, fmt.Errorf("missing rate limit rule for %s", scope)
		}
		if err := rule.Validate(); err != nil {
			return nil, fmt.Errorf("validate rate limit rule for %s: %w", scope, err)
		}
		validated[scope] = rule
	}
	copiedFallbacks := make(map[Scope]*rate.Limiter, len(fallbacks))
	for scope, limiter := range fallbacks {
		if limiter != nil {
			copiedFallbacks[scope] = limiter
		}
	}
	return &PolicyLimiter[Scope]{
		remote:    remote,
		rules:     validated,
		fallbacks: copiedFallbacks,
		log:       log,
		outageLog: rate.NewLimiter(rate.Every(time.Minute), 1),
	}, nil
}

func (l *PolicyLimiter[Scope]) Allow(ctx context.Context, scope Scope, subject string) error {
	rule, ok := l.rules[scope]
	if !ok {
		return errors.New("invalid rate limit scope")
	}
	err := l.remote.Allow(ctx, string(scope), subject, rule)
	if !errors.Is(err, ErrUnavailable) {
		return err
	}
	fallback := l.fallbacks[scope]
	if fallback == nil {
		return err
	}
	if !fallback.Allow() {
		return &ExceededError{
			RetryAfter: time.Second,
		}
	}
	if l.outageLog.Allow() {
		l.log.Warn("Redis rate limit unavailable; using local protection", zap.String("scope", string(scope)))
	}
	return nil
}
