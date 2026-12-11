package capture

import (
	"context"
	"fmt"
	"time"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func (s *Service) startProcessing(
	ctx context.Context,
	item domain.Item,
	correlationID string,
	now time.Time,
) error {
	intent, err := domain.NewProcessingIntent(item.ID(), s.newID(), now)
	if err != nil {
		return fmt.Errorf("create capture processing intent: %w", err)
	}
	if intentErr := s.processing.CreateProcessingIntent(ctx, intent); intentErr != nil {
		return fmt.Errorf("persist capture processing intent: %w", intentErr)
	}
	version, err := s.processing.NextItemEventVersion(ctx, item.OwnerID(), item.ID())
	if err != nil {
		return fmt.Errorf("increment capture event version: %w", err)
	}
	state := intent.State()
	outboxEvent, err := usecase.NewProcessingRequestedOutbox(
		s.newID(),
		item.ID(),
		state.RunID,
		state.Generation,
		version,
		correlationID,
		now,
	)
	if err != nil {
		return fmt.Errorf("build capture event: %w", err)
	}
	if outboxErr := s.processing.AppendOutbox(ctx, outboxEvent); outboxErr != nil {
		return fmt.Errorf("append capture event: %w", outboxErr)
	}
	return nil
}
