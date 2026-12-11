package item

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/usecase"
)

type DeleteCommand struct {
	OwnerID       uuid.UUID
	ItemID        uuid.UUID
	CorrelationID string
}

func (s *Service) Delete(ctx context.Context, command DeleteCommand) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if command.OwnerID == uuid.Nil() || command.ItemID == uuid.Nil() {
		return ErrInvalidRequest
	}
	err := s.transactor.WithinTransaction(ctx, func(ctx context.Context) error {
		item, err := s.repository.GetForUpdate(ctx, command.OwnerID, command.ItemID)
		if err != nil {
			return fmt.Errorf("lock item for deletion: %w", err)
		}
		if item.OwnerID() != command.OwnerID || item.ID() != command.ItemID {
			return ErrItemNotFound
		}

		generation := int64(1)
		intent, err := s.processing.GetProcessingIntentForUpdate(ctx, command.ItemID)
		if err != nil && !errors.Is(err, usecase.ErrProcessingIntentNotFound) {
			return fmt.Errorf("load deletion processing intent: %w", err)
		}
		if err == nil {
			if intent.State().ItemID != command.ItemID {
				return ErrItemNotFound
			}
			generation, err = intent.DeletionGeneration()
			if err != nil {
				return err
			}
		}
		version, err := s.processing.NextItemEventVersion(ctx, command.OwnerID, command.ItemID)
		if err != nil {
			return fmt.Errorf("increment deletion event version: %w", err)
		}
		now := s.now().UTC()
		eventID := s.newID()
		correlationID := command.CorrelationID
		if correlationID == "" {
			correlationID = eventID.String()
		}
		event := events.ItemDeleted{
			EventID:           eventID,
			EventType:         events.ItemDeletedType,
			SchemaVersion:     1,
			OccurredAt:        now,
			ItemID:            command.ItemID,
			ItemVersion:       version,
			CorrelationID:     correlationID,
			DeletedGeneration: generation,
		}
		outboxEvent, err := usecase.MarshalOutboxEvent(
			eventID,
			event.EventType,
			command.ItemID,
			version,
			now,
			event,
		)
		if err != nil {
			return fmt.Errorf("build deletion event: %w", err)
		}
		tombstone := usecase.ItemTombstone{
			ItemID:            command.ItemID,
			DeletedGeneration: generation,
			EventVersion:      version,
			DeletedAt:         now,
		}
		if tombstoneErr := s.processing.CreateItemTombstone(ctx, tombstone); tombstoneErr != nil {
			return fmt.Errorf("persist deletion tombstone: %w", tombstoneErr)
		}
		if outboxErr := s.processing.AppendOutbox(ctx, outboxEvent); outboxErr != nil {
			return fmt.Errorf("append deletion event: %w", outboxErr)
		}
		return s.repository.Delete(ctx, command.OwnerID, command.ItemID)
	})
	if err != nil {
		return fmt.Errorf("delete item transaction: %w", err)
	}
	return nil
}
