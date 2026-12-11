package auth

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

	"github.com/horizoonn/relay/identity/internal/domain"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
)

type Repository interface {
	CreateUser(context.Context, domain.User, string) error
	GetUserByEmailWithPasswordHash(context.Context, string) (domain.User, string, error)
	GetUserWithPasswordForUpdate(context.Context, uuid.UUID) (domain.User, string, error)
	RehashUserPassword(context.Context, uuid.UUID, string) error
	CreateSession(context.Context, domain.Session, [32]byte) error
}

type Transactor interface {
	WithinTransaction(context.Context, func(context.Context) error) error
}

type AccessIssuer interface {
	Issue(uuid.UUID, uuid.UUID, [32]byte, time.Time) (accessjwt.Token, error)
}

type RateLimiter interface {
	Allow(context.Context, identitylimit.Scope, string) error
}

type VerificationQueue interface {
	QueueVerification(context.Context, string) error
}
