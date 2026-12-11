package identityv1

import (
	"context"
	"uuid"

	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
	"github.com/horizoonn/relay/identity/internal/usecase/auth"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

type AuthService interface {
	Register(ctx context.Context, email, password string) (uuid.UUID, error)
	Login(ctx context.Context, email, password string) (auth.LoginResult, error)
}

type RateLimiter interface {
	Allow(ctx context.Context, scope identitylimit.Scope, subject string) error
}

type AccountRequests interface {
	RequestVerification(ctx context.Context, email string) error
	RequestPasswordReset(ctx context.Context, email string) error
}

type AccountService interface {
	VerifyEmail(ctx context.Context, token string) error
	ResetPassword(ctx context.Context, token, newPassword string) error
}

type SessionService interface {
	GetCurrent(ctx context.Context, userID, sessionID uuid.UUID) (session.Current, error)
	Refresh(ctx context.Context, rawRefresh, rawCSRF string) (session.RefreshResult, error)
	Logout(ctx context.Context, rawRefresh, rawCSRF string) error
	ListActive(
		ctx context.Context,
		userID, sessionID uuid.UUID,
		params session.ListParams,
	) (session.Page, error)
	Revoke(
		ctx context.Context,
		userID, callerSessionID, targetSessionID uuid.UUID,
		rawCSRF string,
	) error
	RevokeAll(ctx context.Context, userID, callerSessionID uuid.UUID, rawCSRF string) error
}
