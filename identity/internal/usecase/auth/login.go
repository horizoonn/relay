package auth

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/password"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
	"github.com/horizoonn/relay/identity/internal/secret"
)

type LoginResult struct {
	UserID           uuid.UUID
	SessionID        uuid.UUID
	SessionExpiresAt time.Time
	AccessExpiresAt  time.Time
	AccessToken      string
	RefreshToken     string
	CSRFToken        string
}

func (s *Service) Login(ctx context.Context, email, value string) (LoginResult, error) {
	email, err := domain.NormalizeEmail(email)
	if err != nil || !password.ValidInput(value) {
		return LoginResult{}, ErrInvalidCredentials
	}
	if err = s.limiter.Allow(ctx, identitylimit.LoginAccount, email); err != nil {
		return LoginResult{}, fmt.Errorf("limit account login: %w", err)
	}
	user, hash, err := s.verifyPasswordCredentials(ctx, email, value)
	if err != nil {
		return LoginResult{}, err
	}
	if user.EmailVerifiedAt == nil {
		return LoginResult{}, ErrEmailNotVerified
	}
	needsRehash, err := password.NeedsRehash(hash)
	if err != nil {
		return LoginResult{}, fmt.Errorf("inspect password hash parameters: %w", err)
	}
	var replacementHash string
	if needsRehash {
		replacementHash, err = s.passwords.Hash(ctx, value)
		if err != nil {
			return LoginResult{}, fmt.Errorf("rehash login password: %w", err)
		}
	}
	return s.completeLogin(ctx, user.ID, hash, replacementHash)
}

func (s *Service) verifyPasswordCredentials(
	ctx context.Context,
	email string,
	value string,
) (domain.User, string, error) {
	user, hash, err := s.repo.GetUserByEmailWithPasswordHash(ctx, email)
	missing := errors.Is(err, domain.ErrNotFound)
	if missing {
		hash = s.dummyHash
	} else if err != nil {
		return domain.User{}, "", fmt.Errorf("load password credentials: %w", err)
	}
	matched, err := s.passwords.Verify(ctx, value, hash)
	if err != nil {
		return domain.User{}, "", fmt.Errorf("verify login password: %w", err)
	}
	if !matched || missing || user.State != domain.UserActive {
		return domain.User{}, "", ErrInvalidCredentials
	}
	return user, hash, nil
}

func (s *Service) recheckPasswordCredentials(
	ctx context.Context,
	id uuid.UUID,
	verifiedHash string,
) (domain.User, error) {
	current, currentHash, err := s.repo.GetUserWithPasswordForUpdate(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.User{}, ErrInvalidCredentials
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("lock login credentials: %w", err)
	}
	if current.State != domain.UserActive || currentHash != verifiedHash {
		return domain.User{}, ErrInvalidCredentials
	}
	if current.EmailVerifiedAt == nil {
		return domain.User{}, ErrEmailNotVerified
	}
	return current, nil
}

func (s *Service) completeLogin(
	ctx context.Context,
	userID uuid.UUID,
	verifiedHash, replacementHash string,
) (LoginResult, error) {
	refresh, refreshHash, err := secret.NewPair()
	if err != nil {
		return LoginResult{}, fmt.Errorf("generate refresh credential: %w", err)
	}
	csrf, csrfHash, err := secret.NewPair()
	if err != nil {
		return LoginResult{}, fmt.Errorf("generate session CSRF: %w", err)
	}

	var result LoginResult
	err = s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		current, loadErr := s.recheckPasswordCredentials(ctx, userID, verifiedHash)
		if loadErr != nil {
			return loadErr
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		sess, sessionErr := domain.NewSession(current.ID, csrfHash, now, now.Add(domain.MaxSessionLifetime))
		if sessionErr != nil {
			return fmt.Errorf("create login session: %w", sessionErr)
		}
		if replacementHash != "" {
			if updateErr := s.repo.RehashUserPassword(ctx, current.ID, replacementHash); updateErr != nil {
				return fmt.Errorf("persist replacement password hash: %w", updateErr)
			}
		}
		if createErr := s.repo.CreateSession(ctx, sess, refreshHash); createErr != nil {
			return fmt.Errorf("persist login session: %w", createErr)
		}
		access, issueErr := s.issuer.Issue(current.ID, sess.ID, csrfHash, sess.ExpiresAt)
		if issueErr != nil {
			return fmt.Errorf("issue login access token: %w", issueErr)
		}
		result = LoginResult{
			UserID:           current.ID,
			SessionID:        sess.ID,
			SessionExpiresAt: sess.ExpiresAt,
			AccessToken:      access.Raw,
			AccessExpiresAt:  access.ExpiresAt,
			RefreshToken:     refresh,
			CSRFToken:        csrf,
		}
		return nil
	})
	if err != nil {
		return LoginResult{}, fmt.Errorf("complete login transaction: %w", err)
	}
	return result, nil
}
