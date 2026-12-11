package observability

import (
	"context"
	"time"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/retention"
	"github.com/horizoonn/relay/content/internal/worker"
)

type publisher struct {
	next    outbox.Publisher
	metrics *Metrics
}

func (m *Metrics) Publisher(next outbox.Publisher) outbox.Publisher {
	return &publisher{
		next:    next,
		metrics: m,
	}
}

func (p *publisher) Publish(ctx context.Context, message outbox.Message) error {
	err := p.next.Publish(ctx, message)
	outcome := "success"
	if err != nil {
		outcome = "error"
		if ctx.Err() != nil {
			outcome = "cancelled"
		}
	}
	p.metrics.publications.WithLabelValues(outcome).Inc()
	return err
}

type (
	cleaner struct {
		next    worker.Retention
		metrics *Metrics
	}
)

func (m *Metrics) Cleaner(next worker.Retention) worker.Retention {
	return &cleaner{
		next:    next,
		metrics: m,
	}
}

func (c *cleaner) Batch(ctx context.Context, now time.Time) (retention.Stats, error) {
	stats, err := c.next.Batch(ctx, now)
	outcome := "success"
	if err != nil {
		outcome = "error"
		if ctx.Err() != nil {
			outcome = "cancelled"
		}
	}
	c.metrics.cleanup.WithLabelValues(outcome).Inc()
	if err == nil {
		for kind, count := range map[string]int64{
			"published_outbox": stats.Published,
			"tombstones":       stats.Tombstones,
			"retry_receipts":   stats.RetryReceipts,
		} {
			c.metrics.removed.WithLabelValues(kind).Add(float64(count))
		}
	}
	return stats, err
}
