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
	EmailIP      Scope = "email-request-ip"
	EmailAccount Scope = "email-request-account"
	ActionIP     Scope = "account-action-ip"
	LoginIP      Scope = "login-ip"
	LoginAccount Scope = "login-account"
	RegisterIP   Scope = "register-ip"
	RefreshIP    Scope = "refresh-ip"
	ReadUser     Scope = "read-user"
	LogoutIP     Scope = "logout-ip"
	RevokeUser   Scope = "revoke-user"
)

var allScopes = [...]Scope{
	LoginIP,
	LoginAccount,
	RegisterIP,
	RefreshIP,
	ReadUser,
	LogoutIP,
	RevokeUser,
	EmailIP,
	EmailAccount,
	ActionIP,
}

type Limiter = platformlimit.PolicyLimiter[Scope]

func NewLimiter(
	client *redis.Client,
	key []byte,
	timeout time.Duration,
	rules map[Scope]platformlimit.Rule,
	log *zap.Logger,
) (*Limiter, error) {
	endFallback := rate.NewLimiter(10, 20)
	fallbacks := map[Scope]*rate.Limiter{
		ReadUser:   rate.NewLimiter(50, 100),
		LogoutIP:   endFallback,
		RevokeUser: endFallback,
	}
	return platformlimit.NewPolicyLimiter(
		client,
		"identity:v1",
		key,
		timeout,
		allScopes[:],
		rules,
		fallbacks,
		log,
	)
}
