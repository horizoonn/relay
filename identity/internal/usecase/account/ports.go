package account

import (
	"context"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

type Repository interface {
	GetUserForUpdate(context.Context, uuid.UUID) (domain.User, error)
	UpdateUserPasswordHash(context.Context, uuid.UUID, string, time.Time) error
	VerifyUserEmail(context.Context, uuid.UUID, time.Time) error
	GetAccountToken(context.Context, [32]byte) (domain.AccountToken, error)
	ConsumeAccountToken(context.Context, [32]byte, time.Time) error
	InvalidateResetTokens(context.Context, uuid.UUID, time.Time) error
	RevokeAllSessions(context.Context, uuid.UUID, time.Time) error
}

type Transactor interface {
	WithinTransaction(context.Context, func(context.Context) error) error
}
