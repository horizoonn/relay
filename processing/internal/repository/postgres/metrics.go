package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/processing/internal/observability"
)

func (r *Repository) MetricsSnapshot(ctx context.Context) (observability.Stats, error) {
	ctx, cancel := context.WithTimeout(ctx, r.operationTimeout)
	defer cancel()

	const query = `
		SELECT
			count(*) FILTER (WHERE r.state = 'pending'),
			min(r.created_at) FILTER (WHERE r.state = 'pending'),

			count(*) FILTER (WHERE r.state = 'result_pending' AND s.quarantined_at IS NULL),
			min(s.created_at) FILTER (WHERE r.state = 'result_pending' AND s.quarantined_at IS NULL),
			count(s.quarantined_at),
			min(s.quarantined_at),

			(SELECT count(*) FROM processing.results),
			(SELECT min(created_at) FROM processing.results)
		FROM processing.runs r
		LEFT JOIN processing.results s ON s.run_id = r.run_id
		WHERE r.state NOT IN ('completed', 'cancelled')
	`

	var snapshot observability.Stats
	var pendingAt, resultPendingAt, quarantineAt, payloadsAt pgtype.Timestamptz
	err := r.pool.QueryRow(ctx, query).Scan(
		&snapshot.Pending.Count, &pendingAt,
		&snapshot.ResultPending.Count, &resultPendingAt,
		&snapshot.Quarantined.Count, &quarantineAt,
		&snapshot.Payloads.Count, &payloadsAt,
	)
	if err != nil {
		return observability.Stats{}, err
	}
	for _, field := range []struct {
		queue *observability.QueueStats
		value pgtype.Timestamptz
	}{
		{&snapshot.Pending, pendingAt},
		{&snapshot.ResultPending, resultPendingAt},
		{&snapshot.Quarantined, quarantineAt},
		{&snapshot.Payloads, payloadsAt},
	} {
		if field.value.Valid {
			field.queue.OldestAt = field.value.Time
		}
	}
	return snapshot, nil
}
