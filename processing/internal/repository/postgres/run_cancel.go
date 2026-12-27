package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const MaxCancellationBatch = 100

func (t *Tx) RecordCancellation(
	ctx context.Context,
	itemID uuid.UUID,
	generation int64,
	receivedAt time.Time,
) error {
	if itemID == uuid.Nil() || generation <= 0 || !domain.ValidRunTime(receivedAt) {
		return domain.ErrInvalidRun
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	if err := t.lockItem(ctx, itemID); err != nil {
		return fmt.Errorf("lock cancelled item: %w", err)
	}
	_, err := t.tx.Exec(ctx, `
		INSERT INTO processing.cancellations (item_id, deleted_generation, received_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (item_id) DO UPDATE
		SET deleted_generation = GREATEST(processing.cancellations.deleted_generation, EXCLUDED.deleted_generation),
			received_at = GREATEST(processing.cancellations.received_at, EXCLUDED.received_at)
	`, itemID, generation, receivedAt)
	if err != nil {
		return fmt.Errorf("record item cancellation: %w", err)
	}
	return nil
}

func (t *Tx) CancelRun(ctx context.Context, runID uuid.UUID, cancelledAt time.Time) (bool, error) {
	if runID == uuid.Nil() {
		return false, domain.ErrInvalidRun
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return false, err
	}
	changed, err := run.Cancel(cancelledAt)
	if err != nil {
		return false, err
	}
	if err := t.persistTerminal(ctx, run); err != nil {
		return false, err
	}
	return changed, nil
}

func (t *Tx) CancelDeletedRuns(
	ctx context.Context,
	itemID uuid.UUID,
	limit int,
	cancelledAt time.Time,
) ([]domain.Run, error) {
	if itemID == uuid.Nil() || limit < 1 || limit > MaxCancellationBatch {
		return nil, domain.ErrInvalidRun
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	if err := t.lockItem(ctx, itemID); err != nil {
		return nil, fmt.Errorf("lock deletion cleanup: %w", err)
	}
	var generation int64
	if err := t.tx.QueryRow(
		ctx,
		`SELECT deleted_generation FROM processing.cancellations WHERE item_id = $1`,
		itemID,
	).Scan(&generation); err != nil {
		return nil, fmt.Errorf("read deletion boundary: %w", err)
	}
	rows, err := t.tx.Query(ctx, `SELECT `+runColumns+`
		FROM processing.runs r
		WHERE item_id = $1 AND generation <= $2
			AND (
				state NOT IN ('completed', 'cancelled')
				OR EXISTS (SELECT 1 FROM processing.results s WHERE s.run_id = r.run_id)
			)
		ORDER BY generation, run_id
		LIMIT $3
		FOR UPDATE
	`, itemID, generation, limit)
	if err != nil {
		return nil, fmt.Errorf("select deleted runs: %w", err)
	}
	runs := make([]domain.Run, 0, limit)
	for rows.Next() {
		run, scanErr := scanRun(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		runs = append(runs, run)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read deleted runs: %w", err)
	}
	for i := range runs {
		if _, cancelErr := runs[i].Cancel(cancelledAt); cancelErr != nil {
			return nil, cancelErr
		}
		if persistErr := t.persistTerminal(ctx, runs[i]); persistErr != nil {
			return nil, persistErr
		}
	}
	return runs, nil
}

func (t *Tx) persistTerminal(ctx context.Context, run domain.Run) error {
	_, err := t.tx.Exec(
		ctx,
		`
			UPDATE processing.runs
			SET state = $2, completed_at = $3, updated_at = $4
			WHERE run_id = $1
		`,
		run.ID(),
		run.State(),
		run.CompletedAt(),
		run.UpdatedAt(),
	)
	if err != nil {
		return fmt.Errorf("record terminal run: %w", err)
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM processing.results WHERE run_id = $1`, run.ID()); err != nil {
		return fmt.Errorf("clean terminal payload: %w", err)
	}
	return nil
}
