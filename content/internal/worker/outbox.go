package worker

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

const (
	outboxLeaderRetryDelay  = time.Second
	outboxPollInterval      = 250 * time.Millisecond
	outboxRepublishInterval = 30 * time.Second
	outboxStatsInterval     = time.Minute
	outboxBacklogWarnAge    = 5 * time.Minute
)

type OutboxLeadership interface {
	WithOutboxLeadership(ctx context.Context, fn func(context.Context) error) (bool, error)
}

type Outbox struct {
	republish *republish.Service
	leader    OutboxLeadership
	service   *outbox.Service
	log       *zap.Logger
}

func NewOutbox(
	leader OutboxLeadership,
	service *outbox.Service,
	republisher *republish.Service,
	log *zap.Logger,
) *Outbox {
	return &Outbox{
		leader:    leader,
		service:   service,
		republish: republisher,
		log:       log,
	}
}

func (w *Outbox) Run(ctx context.Context) {
	for ctx.Err() == nil {
		_, err := w.leader.WithOutboxLeadership(ctx, w.publish)
		if err != nil && ctx.Err() == nil {
			w.log.Error("Outbox publisher interrupted", logger.ErrorFields(err)...)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(outboxLeaderRetryDelay):
		}
	}
}

func (w *Outbox) publish(ctx context.Context) error {
	poll := time.NewTicker(outboxPollInterval)
	defer poll.Stop()
	nextStats := time.Time{}
	nextRepublish := time.Time{}
	for {
		if w.republish != nil && time.Now().After(nextRepublish) {
			count, err := w.republish.Batch(ctx, time.Now().UTC())
			nextRepublish = time.Now().Add(outboxRepublishInterval)
			if err != nil && ctx.Err() == nil {
				w.log.Warn("Pending processing intents republish interrupted", logger.ErrorFields(err)...)
			}
			if count > 0 {
				w.log.Info("Pending processing intents republished", zap.Int("count", count))
			}
		}
		if err := w.service.PublishBatch(ctx); err != nil {
			return err
		}
		if time.Now().After(nextStats) {
			stats, err := w.service.Stats(ctx)
			if err != nil {
				return err
			}
			oldestAge := time.Duration(0)
			if !stats.OldestPendingAt.IsZero() {
				oldestAge = max(time.Duration(0), time.Since(stats.OldestPendingAt))
			}
			fields := []zap.Field{
				zap.Int64("pending", stats.Pending),
				zap.Int64("quarantined", stats.Quarantined),
				zap.Duration("oldest_pending_age", oldestAge),
			}
			if stats.Quarantined > 0 || oldestAge > outboxBacklogWarnAge {
				w.log.Warn("Outbox backlog", fields...)
			} else {
				w.log.Info("Outbox publisher status", fields...)
			}
			nextStats = time.Now().Add(outboxStatsInterval)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}
