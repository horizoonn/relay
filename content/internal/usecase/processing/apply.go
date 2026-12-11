package processing

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func (s *InternalService) Apply(ctx context.Context, command ApplyCommand) (ApplyResult, error) {
	if err := ctx.Err(); err != nil {
		return ApplyResult{}, err
	}
	if err := command.Validate(); err != nil {
		return ApplyResult{}, fmt.Errorf("validate Apply: %w", err)
	}
	c := command.Completion
	var result ApplyResult
	err := s.transactor.WithinTransaction(ctx, func(ctx context.Context) error {
		item, intent, err := s.lockIntent(ctx, c.Attempt.ItemID)
		if err != nil {
			return err
		}
		if intent == nil {
			result.StaleReason = StaleRun
			return nil
		}
		state := intent.State()
		if state.RunID != c.Attempt.RunID || state.Generation != c.Attempt.Generation {
			result.StaleReason = StaleRun
			return nil
		}
		var previous *domain.EnrichmentSnapshot
		if state.Status != domain.ProcessingReady && state.Status != domain.ProcessingFailed {
			snapshot, snapshotErr := s.repository.GetEnrichmentSnapshot(ctx, item.ID())
			if snapshotErr != nil && !errors.Is(snapshotErr, usecase.ErrEnrichmentSnapshotNotFound) {
				return fmt.Errorf("read accepted snapshot: %w", snapshotErr)
			}
			if snapshotErr == nil {
				previous = &snapshot
			}
		}
		now := s.now().UTC()
		decision, err := intent.ApplyResult(c, previous, now)
		if errors.Is(err, domain.ErrStaleProcessingAttempt) {
			result.StaleReason = StaleAttempt
			return nil
		}
		if err != nil {
			return fmt.Errorf("apply processing result: %w", err)
		}
		state = intent.State()
		result.Decision = decision
		result.SnapshotDecision = state.SnapshotDecision
		if decision == domain.ProcessingAlreadyApplied {
			return nil
		}
		if state.SnapshotDecision == domain.SnapshotAccepted {
			snapshot, snapshotErr := domain.NewEnrichmentSnapshot(
				item.ID(),
				state.RunID,
				state.Generation,
				c.ResultID,
				c.Result,
				now,
			)
			if snapshotErr != nil {
				return snapshotErr
			}
			if err := s.repository.SaveEnrichmentSnapshot(ctx, snapshot); err != nil {
				return fmt.Errorf("save accepted snapshot: %w", err)
			}
		}
		if err := s.repository.UpdateProcessingIntent(ctx, *intent); err != nil {
			return fmt.Errorf("persist Apply receipt: %w", err)
		}
		return s.appendCompleted(ctx, item, state, command.CorrelationID, now)
	})
	if err != nil {
		return ApplyResult{}, fmt.Errorf("Apply transaction: %w", err)
	}
	return result, nil
}

func (s *InternalService) appendCompleted(
	ctx context.Context,
	item domain.Item,
	state domain.ProcessingIntentState,
	correlationID string,
	now time.Time,
) error {
	version, err := s.repository.NextItemEventVersion(ctx, item.OwnerID(), item.ID())
	if err != nil {
		return fmt.Errorf("increment Apply event version: %w", err)
	}
	eventID := s.newID()
	if correlationID == "" {
		correlationID = eventID.String()
	}
	event := events.ProcessingCompleted{
		EventID:          eventID,
		EventType:        events.ProcessingCompletedType,
		SchemaVersion:    1,
		OccurredAt:       now,
		ItemID:           item.ID(),
		ItemVersion:      version,
		CorrelationID:    correlationID,
		RunID:            state.RunID,
		Generation:       state.Generation,
		Outcome:          string(state.Outcome),
		SnapshotDecision: string(state.SnapshotDecision),
	}
	outboxEvent, err := usecase.MarshalOutboxEvent(
		eventID,
		event.EventType,
		item.ID(),
		version,
		now,
		event,
	)
	if err != nil {
		return fmt.Errorf("build processing completed event: %w", err)
	}
	if err := s.repository.AppendOutbox(ctx, outboxEvent); err != nil {
		return fmt.Errorf("append processing completed event: %w", err)
	}
	return nil
}

func (c ApplyCommand) Validate() error {
	if err := c.Completion.Attempt.Validate(); err != nil {
		return ErrInvalidRequest
	}
	if c.Completion.Attempt.Phase != domain.ProcessingDeliver || c.Completion.ResultID == uuid.Nil() {
		return ErrInvalidRequest
	}
	return c.Completion.Result.Validate()
}
