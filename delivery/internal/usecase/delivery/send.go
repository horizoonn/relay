package delivery

import (
	"context"
	"crypto/sha256"
	"strings"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *Service) Send(
	ctx context.Context,
	ownerID, clientID, itemID uuid.UUID,
	key string,
) (uuid.UUID, error) {
	if ownerID == uuid.Nil() ||
		clientID == uuid.Nil() ||
		itemID == uuid.Nil() ||
		len(key) > maxSendKeyLength ||
		strings.TrimSpace(key) == "" ||
		strings.ContainsFunc(key, func(r rune) bool { return r < 32 || r > 126 }) {
		return uuid.Nil(), domain.ErrInvalid
	}

	fingerprint := sha256.Sum256([]byte("send/v1/" + clientID.String() + "/" + itemID.String()))
	now := s.now().UTC()
	if existing, err := s.repo.FindReceipt(ctx, ownerID, key, fingerprint, now); err != nil || existing != uuid.Nil() {
		return existing, err
	}
	if err := s.repo.RequireClient(ctx, ownerID, clientID, false); err != nil {
		return uuid.Nil(), err
	}
	if err := s.content.CheckItem(ctx, ownerID, itemID); err != nil {
		return uuid.Nil(), err
	}

	deliveryID := uuid.New()
	err := s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		now := s.now().UTC()
		claimed, err := s.repo.ClaimReceipt(ctx, ownerID, key, fingerprint, deliveryID, now)
		if err != nil {
			return err
		}
		if !claimed {
			deliveryID, err = s.repo.FindReceipt(ctx, ownerID, key, fingerprint, now)
			return err
		}
		if err := s.repo.LockItem(ctx, itemID); err != nil {
			return err
		}
		if err := s.repo.RequireLiveItem(ctx, itemID); err != nil {
			return err
		}
		return s.repo.Insert(ctx, ownerID, clientID, domain.Delivery{
			ID:        deliveryID,
			ItemID:    itemID,
			State:     domain.Pending,
			CreatedAt: now,
		})
	})
	if err != nil {
		return uuid.Nil(), err
	}
	return deliveryID, nil
}
