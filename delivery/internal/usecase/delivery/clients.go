package delivery

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *Service) Register(
	ctx context.Context,
	ownerID uuid.UUID,
	name string,
) (domain.Client, error) {
	name = strings.TrimSpace(name)
	if ownerID == uuid.Nil() ||
		!utf8.ValidString(name) ||
		name == "" ||
		utf8.RuneCountInString(name) > maxClientNameLen ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return domain.Client{}, domain.ErrInvalid
	}

	client := domain.Client{
		ID:           uuid.New(),
		Name:         name,
		RegisteredAt: s.now().UTC(),
	}
	err := s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if err := s.repo.LockClientRegistrations(ctx, ownerID); err != nil {
			return err
		}
		count, err := s.repo.CountActiveClients(ctx, ownerID)
		if err != nil {
			return err
		}
		if count >= MaxActiveClients {
			return domain.ErrClientLimit
		}
		return s.repo.Register(ctx, ownerID, client)
	})
	if err != nil {
		return domain.Client{}, err
	}
	return client, nil
}

func (s *Service) ListClients(ctx context.Context, ownerID uuid.UUID) ([]domain.Client, error) {
	return s.repo.ListClients(ctx, ownerID)
}

func (s *Service) Revoke(ctx context.Context, ownerID, clientID uuid.UUID) error {
	return s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if err := s.repo.LockClientRegistrations(ctx, ownerID); err != nil {
			return err
		}
		return s.repo.Revoke(ctx, ownerID, clientID, s.now().UTC())
	})
}
