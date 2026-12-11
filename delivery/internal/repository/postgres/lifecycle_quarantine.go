package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (r *Repository) QuarantineLifecycle(
	ctx context.Context,
	partition int32,
	offset int64,
	now time.Time,
) error {
	opCtx, cancel, err := r.txWithTimeout(ctx)
	if err != nil {
		return fmt.Errorf("quarantine lifecycle: %w", err)
	}
	defer cancel()

	db := r.executor(opCtx)
	if _, err := db.Exec(opCtx, `SELECT pg_advisory_xact_lock($1, 1)`, advisoryLockLifecycleQuaran); err != nil {
		return fmt.Errorf("lock lifecycle quarantine: %w", err)
	}

	const existsQuery = `
		SELECT EXISTS (
			SELECT 1
			FROM delivery.lifecycle_quarantine
			WHERE partition = $1 AND record_offset = $2
		)
	`
	var exists bool
	if err := db.QueryRow(opCtx, existsQuery, partition, offset).Scan(&exists); err != nil {
		return fmt.Errorf("check quarantined lifecycle record: %w", err)
	}
	if exists {
		return nil
	}

	var count int
	if err := db.QueryRow(opCtx, `SELECT count(*) FROM delivery.lifecycle_quarantine`).Scan(&count); err != nil {
		return fmt.Errorf("count lifecycle quarantine: %w", err)
	}
	if count >= maxLifecycleQuarantineRecords {
		return domain.ErrQuarantineFull
	}

	const insertQuery = `
		INSERT INTO delivery.lifecycle_quarantine (partition, record_offset, recorded_at)
		VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING
	`
	if _, err := db.Exec(opCtx, insertQuery, partition, offset, now); err != nil {
		return fmt.Errorf("insert lifecycle quarantine record: %w", err)
	}
	return nil
}
