package email

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
)

type EmailQueue interface {
	CreateEmailJob(context.Context, MailJob) error
}

type RateLimiter interface {
	Allow(context.Context, identitylimit.Scope, string) error
}

type DeliveryUsers interface {
	GetUserByEmail(context.Context, string) (domain.User, error)
	GetUserForUpdateByEmail(context.Context, string) (domain.User, error)
	GetPasswordUpdatedAt(context.Context, uuid.UUID) (time.Time, error)
}

type DeliveryTokens interface {
	CreateAccountToken(context.Context, domain.AccountToken) error
	GetAccountToken(context.Context, [32]byte) (domain.AccountToken, error)
}

type MailQueue interface {
	ClaimEmailJob(context.Context, time.Time) (MailJob, error)
	MarkEmailJobPrepared(context.Context, MailJob, domain.User) error
	DeleteEmailJob(context.Context, MailJob) error
	RetryEmailJob(context.Context, MailJob, time.Time) error
}

type Sender interface {
	Send(context.Context, Mail) error
}

type Transactor interface {
	WithinTransaction(context.Context, func(context.Context) error) error
}

type DeliveryFailure interface {
	error
	Permanent() bool
}
