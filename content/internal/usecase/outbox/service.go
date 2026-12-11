package outbox

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	MaxEventBytes    = 16 << 10
	publishBatchSize = 50
	maxRetryExponent = 6
	maxRetryCeiling  = time.Minute
)

type Service struct {
	repo      Repository
	publisher Publisher
	now       func() time.Time
}

func NewService(repo Repository, publisher Publisher) *Service {
	return &Service{
		repo:      repo,
		publisher: publisher,
		now:       time.Now,
	}
}

func (s *Service) PublishBatch(ctx context.Context) error {
	batch, err := s.repo.ListPendingOutbox(ctx, s.now().UTC(), publishBatchSize)
	if err != nil {
		return err
	}
	brokerUnavailable := false
	for _, event := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		message, err := messageFor(event)
		if err != nil {
			if err := s.repo.QuarantineOutbox(ctx, event.EventID, s.now().UTC()); err != nil {
				return err
			}
			continue
		}
		if brokerUnavailable {
			continue
		}
		if err := s.publisher.Publish(ctx, message); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			nextAttempt := s.now().UTC().Add(retryDelay(event.Attempts))
			if err := s.repo.ScheduleOutboxRetry(ctx, event.EventID, nextAttempt); err != nil {
				return err
			}
			brokerUnavailable = true
			continue
		}
		if err := s.repo.MarkOutboxPublished(ctx, event.EventID, s.now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Stats(ctx context.Context) (Stats, error) {
	return s.repo.OutboxStats(ctx)
}

func messageFor(event usecase.OutboxEvent) (Message, error) {
	if len(event.Payload) == 0 || len(event.Payload) > MaxEventBytes {
		return Message{}, events.ErrInvalidEvent
	}
	var envelope events.Envelope
	var topic string
	switch event.EventType {
	case events.ProcessingRequestedType:
		value, err := events.DecodeProcessingRequested(event.Payload)
		if err != nil {
			return Message{}, err
		}
		envelope = value.Envelope
		topic = events.ProcessingTopic
	case events.ItemDeletedType:
		value, err := events.DecodeItemDeleted(event.Payload)
		if err != nil {
			return Message{}, err
		}
		envelope = value.Envelope
		topic = events.LifecycleTopic
	case events.ProcessingCompletedType:
		value, err := events.DecodeProcessingCompleted(event.Payload)
		if err != nil {
			return Message{}, err
		}
		envelope = value.Envelope
		topic = events.LifecycleTopic
	case events.ItemEnrichedType:
		value, err := events.DecodeItemEnriched(event.Payload)
		if err != nil {
			return Message{}, err
		}
		envelope = value.Envelope
		topic = events.LifecycleTopic
	default:
		return Message{}, events.ErrInvalidEvent
	}
	if envelope.EventID != event.EventID ||
		envelope.ItemID != event.AggregateID ||
		envelope.ItemVersion != event.EventVersion ||
		!envelope.OccurredAt.Truncate(time.Microsecond).Equal(event.CreatedAt.Truncate(time.Microsecond)) {
		return Message{}, fmt.Errorf("outbox identity: %w", events.ErrInvalidEvent)
	}
	return Message{
		Topic: topic,
		Key:   event.AggregateID.String(),
		Value: event.Payload,
	}, nil
}

func retryDelay(attempt int32) time.Duration {
	exponent := min(max(attempt, 0), maxRetryExponent)
	ceiling := min(time.Second*time.Duration(1<<exponent), maxRetryCeiling)
	return ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)+1)) //nolint:gosec // Retry jitter is not security sensitive.
}
