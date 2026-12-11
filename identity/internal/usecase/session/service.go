package session

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

type Service struct {
	users    UserRepository
	sessions SessionRepository
	tx       Transactor
	issuer   AccessIssuer
}

func NewService(
	users UserRepository,
	sessions SessionRepository,
	tx Transactor,
	issuer AccessIssuer,
) (*Service, error) {
	if users == nil || sessions == nil || tx == nil || issuer == nil {
		return nil, errors.New("session service requires repositories, transactor and issuer")
	}
	return &Service{
		users:    users,
		sessions: sessions,
		tx:       tx,
		issuer:   issuer,
	}, nil
}

func (s *Service) lockUserSession(
	ctx context.Context,
	userID, sessionID uuid.UUID,
	requireActiveUser bool,
) (domain.User, domain.Session, error) {
	if userID == uuid.Nil() || sessionID == uuid.Nil() {
		return domain.User{}, domain.Session{}, ErrUnauthenticated
	}
	user, err := s.users.GetUserForUpdate(ctx, userID)
	if err != nil {
		return domain.User{}, domain.Session{}, fmt.Errorf("lock session user: %w", authenticationError(err))
	}
	if validateErr := user.Validate(); validateErr != nil {
		return domain.User{}, domain.Session{}, fmt.Errorf("validate locked session user: %w", validateErr)
	}
	if user.ID != userID || (requireActiveUser && user.State != domain.UserActive) {
		return domain.User{}, domain.Session{}, ErrUnauthenticated
	}
	current, err := s.sessions.GetSessionForUpdate(ctx, userID, sessionID)
	if err != nil {
		return domain.User{}, domain.Session{}, fmt.Errorf("lock session: %w", authenticationError(err))
	}
	if validateErr := current.Validate(); validateErr != nil {
		return domain.User{}, domain.Session{}, fmt.Errorf("validate locked session: %w", validateErr)
	}
	if current.ID != sessionID || current.UserID != userID {
		return domain.User{}, domain.Session{}, ErrUnauthenticated
	}
	return user, current, nil
}
