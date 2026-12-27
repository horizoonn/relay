package delivery

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func validSendArgs(ownerID, clientID, itemID uuid.UUID, key string) bool {
	return ownerID != uuid.Nil() &&
		clientID != uuid.Nil() &&
		itemID != uuid.Nil() &&
		len(key) <= maxSendKeyLength &&
		strings.TrimSpace(key) != "" &&
		!strings.ContainsFunc(key, func(r rune) bool { return r < 32 || r > 126 })
}

func (s *Service) Send(
	ctx context.Context,
	ownerID, clientID, itemID uuid.UUID,
	key string,
) (uuid.UUID, bool, error) {
	if !validSendArgs(ownerID, clientID, itemID, key) {
		return uuid.Nil(), false, domain.ErrInvalid
	}

	fingerprint := sha256.Sum256([]byte("send/v1/" + clientID.String() + "/" + itemID.String()))
	now := s.now().UTC()
	if existing, err := s.repo.FindReceipt(ctx, ownerID, key, fingerprint, now); err != nil || existing != uuid.Nil() {
		return existing, false, err
	}
	if err := s.repo.RequireClient(ctx, ownerID, clientID, false); err != nil {
		return uuid.Nil(), false, err
	}
	if err := s.content.CheckItem(ctx, ownerID, itemID); err != nil {
		return uuid.Nil(), false, err
	}

	deliveryID := uuid.New()
	var created bool
	err := s.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		now := s.now().UTC()
		claimed, err := s.repo.ClaimReceipt(ctx, ownerID, key, fingerprint, deliveryID, now)
		if err != nil {
			return err
		}
		created = claimed
		if !claimed {
			deliveryID, err = s.repo.FindReceipt(ctx, ownerID, key, fingerprint, now)
			if err != nil {
				return err
			}
			if deliveryID == uuid.Nil() {
				return errors.New("delivery receipt expired during replay")
			}
			return nil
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
		return uuid.Nil(), false, err
	}
	return deliveryID, created, nil
}
