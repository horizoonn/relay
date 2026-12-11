package item

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type TitlePatch struct {
	Present bool
	Value   *string
}

type PatchCommand struct {
	OwnerID      uuid.UUID
	ItemID       uuid.UUID
	Keep         *bool
	ReviewStatus *domain.ReviewStatus
	DisplayTitle TitlePatch
}

func (s *Service) Patch(
	ctx context.Context,
	command PatchCommand,
) (usecase.ItemDetail, error) {
	if command.OwnerID == uuid.Nil() || command.ItemID == uuid.Nil() {
		return usecase.ItemDetail{}, ErrInvalidRequest
	}
	emptyPatch := command.Keep == nil && command.ReviewStatus == nil && !command.DisplayTitle.Present
	invalidTitlePatch := !command.DisplayTitle.Present && command.DisplayTitle.Value != nil
	if emptyPatch || invalidTitlePatch {
		return usecase.ItemDetail{}, ErrInvalidRequest
	}
	var result usecase.ItemDetail
	err := s.transactor.WithinTransaction(ctx, func(ctx context.Context) error {
		var transactionErr error
		result, transactionErr = s.patchInTransaction(ctx, command)
		return transactionErr
	})
	if err != nil {
		return usecase.ItemDetail{}, fmt.Errorf("patch item transaction: %w", err)
	}
	return result, nil
}

func (s *Service) patchInTransaction(
	ctx context.Context,
	command PatchCommand,
) (usecase.ItemDetail, error) {
	item, err := s.repository.GetForUpdate(ctx, command.OwnerID, command.ItemID)
	if err != nil {
		return usecase.ItemDetail{}, fmt.Errorf("get item for patch: %w", err)
	}
	if item.OwnerID() != command.OwnerID || item.ID() != command.ItemID {
		return usecase.ItemDetail{}, ErrItemNotFound
	}
	now := s.now().UTC()
	if now.IsZero() {
		return usecase.ItemDetail{}, fmt.Errorf("%w: missing patch time", ErrInvalidRequest)
	}
	changed, applyErr := applyPatch(&item, command, now)
	if applyErr != nil {
		return usecase.ItemDetail{}, applyErr
	}
	if changed {
		if updateErr := s.repository.Update(ctx, item); updateErr != nil {
			return usecase.ItemDetail{}, fmt.Errorf("update item: %w", updateErr)
		}
	}
	detail, err := s.repository.GetDetail(ctx, command.OwnerID, command.ItemID)
	if err != nil {
		return usecase.ItemDetail{}, fmt.Errorf("load patched item detail: %w", err)
	}
	if detail.OwnerID() != command.OwnerID || detail.ID() != command.ItemID {
		return usecase.ItemDetail{}, ErrItemNotFound
	}
	return detail, nil
}

func applyPatch(item *domain.Item, command PatchCommand, now time.Time) (bool, error) {
	changed := false
	if command.Keep != nil {
		mutation, err := item.SetKeep(*command.Keep, now)
		if err != nil {
			return false, err
		}
		changed = changed || mutation
	}
	if command.ReviewStatus != nil {
		mutation, err := item.SetReviewStatus(*command.ReviewStatus, now)
		if err != nil {
			return false, err
		}
		changed = changed || mutation
	}
	if command.DisplayTitle.Present {
		var mutation bool
		var err error
		if command.DisplayTitle.Value == nil {
			mutation, err = item.ClearDisplayTitle(now)
		} else {
			mutation, err = item.SetDisplayTitle(*command.DisplayTitle.Value, now)
		}
		if err != nil {
			return false, err
		}
		changed = changed || mutation
	}
	return changed, nil
}
