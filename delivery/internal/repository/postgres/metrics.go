package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func (r *Repository) PendingMetrics(ctx context.Context) (int64, time.Time, error) {
	opCtx, cancel := r.withTimeout(ctx)
	defer cancel()

	const query = `
		SELECT count(*), min(created_at)
		FROM delivery.deliveries
		WHERE state = 'pending'
	`
	var count int64
	var oldest pgtype.Timestamptz
	err := r.executor(opCtx).QueryRow(opCtx, query).Scan(&count, &oldest)
	return count, oldest.Time, err
}
