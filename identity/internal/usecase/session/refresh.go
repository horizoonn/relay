package session

import (
	"context"
	"crypto/subtle"
	"fmt"
	"math"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/secret"
)

type RefreshResult struct {
	UserID           uuid.UUID
	SessionID        uuid.UUID
	SessionExpiresAt time.Time
	AccessExpiresAt  time.Time
	AccessToken      string
	RefreshToken     string
}

func (s *Service) Refresh(
	ctx context.Context,
	rawRefresh string,
	rawCSRF string,
) (RefreshResult, error) {
	hash, err := secret.Digest(rawRefresh)
	if err != nil {
		return RefreshResult{}, ErrUnauthenticated
	}
	csrfHash, err := secret.Digest(rawCSRF)
	if err != nil {
		return RefreshResult{}, ErrCSRF
	}
	initial, err := s.sessions.GetSessionByRefreshHash(ctx, hash)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("load refresh session: %w", authenticationError(err))
	}
	var result RefreshResult
	var outcome error
	err = s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		user, current, lockErr := s.lockUserSession(ctx, initial.UserID, initial.ID, false)
		if lockErr != nil {
			return lockErr
		}
		if subtle.ConstantTimeCompare(current.CSRFHash[:], csrfHash[:]) != 1 {
			return ErrCSRF
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		if user.State != domain.UserActive || !current.Active(now) {
			return ErrUnauthenticated
		}
		credential, loadErr := s.loadRefreshCredential(ctx, hash, current, now)
		if loadErr != nil {
			return loadErr
		}
		decision, decisionErr := current.DecideRefresh(credential, now)
		if decisionErr != nil {
			return fmt.Errorf("decide refresh: %w", decisionErr)
		}
		switch decision {
		case domain.RefreshConflict:
			return ErrRefreshConflict
		case domain.RefreshRevoke:
			if revokeErr := s.sessions.RevokeSession(ctx, current.UserID, current.ID, now); revokeErr != nil {
				return fmt.Errorf("revoke replayed session: %w", revokeErr)
			}

			outcome = ErrUnauthenticated
			return nil
		case domain.RefreshRotate:
			var rotateErr error
			result, rotateErr = s.rotateRefresh(ctx, current, credential, now)
			return rotateErr
		}
		return domain.ErrInvalidRefreshCredential
	})
	if err != nil {
		return RefreshResult{}, fmt.Errorf("refresh session transaction: %w", err)
	}
	if outcome != nil {
		return RefreshResult{}, outcome
	}
	return result, nil
}

func (s *Service) loadRefreshCredential(
	ctx context.Context,
	hash [32]byte,
	current domain.Session,
	now time.Time,
) (domain.RefreshCredential, error) {
	credential, err := s.sessions.GetRefreshCredential(ctx, hash)
	if err != nil {
		return domain.RefreshCredential{}, fmt.Errorf("load refresh credential: %w", authenticationError(err))
	}
	if credential.SessionID != current.ID || credential.TokenHash != hash ||
		credential.CreatedAt.Before(current.CreatedAt) || credential.ExpiresAt.After(current.ExpiresAt) {
		return domain.RefreshCredential{}, domain.ErrInvalidRefreshCredential
	}
	if now.Before(credential.CreatedAt) || !now.Before(credential.ExpiresAt) {
		return domain.RefreshCredential{}, ErrUnauthenticated
	}
	return credential, nil
}

func (s *Service) rotateRefresh(
	ctx context.Context,
	current domain.Session,
	credential domain.RefreshCredential,
	now time.Time,
) (RefreshResult, error) {
	if credential.Generation == math.MaxInt64 {
		return RefreshResult{}, domain.ErrInvalidRefreshCredential
	}
	raw, nextHash, err := secret.NewPair()
	if err != nil {
		return RefreshResult{}, fmt.Errorf("generate replacement refresh credential: %w", err)
	}
	next := domain.RefreshCredential{
		TokenHash:  nextHash,
		SessionID:  current.ID,
		Generation: credential.Generation + 1,
		CreatedAt:  now,
		ExpiresAt:  credential.ExpiresAt,
	}
	if validateErr := next.Validate(); validateErr != nil {
		return RefreshResult{}, fmt.Errorf("validate replacement refresh credential: %w", validateErr)
	}
	if rotateErr := s.sessions.RotateRefreshCredential(ctx, credential.TokenHash, next); rotateErr != nil {
		return RefreshResult{}, fmt.Errorf("persist refresh rotation: %w", rotateErr)
	}
	access, err := s.issuer.Issue(current.UserID, current.ID, current.CSRFHash, current.ExpiresAt)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("issue refreshed access token: %w", err)
	}
	return RefreshResult{
		UserID:           current.UserID,
		SessionID:        current.ID,
		SessionExpiresAt: current.ExpiresAt,
		AccessExpiresAt:  access.ExpiresAt,
		AccessToken:      access.Raw,
		RefreshToken:     raw,
	}, nil
}
