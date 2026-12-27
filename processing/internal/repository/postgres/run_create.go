package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) CreateRun(ctx context.Context, run domain.Run) (bool, error) {
	if err := run.ValidateForCreation(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	if err := t.lockItem(ctx, run.ItemID()); err != nil {
		return false, fmt.Errorf("lock run target: %w", err)
	}
	exists, err := t.existingRun(ctx, run)
	if err != nil || exists {
		return false, err
	}
	var cancelled bool
	err = t.tx.QueryRow(
		ctx,
		`
			SELECT EXISTS (
				SELECT 1 FROM processing.cancellations
				WHERE item_id = $1 AND deleted_generation >= $2
			)
		`,
		run.ItemID(),
		run.Generation(),
	).Scan(&cancelled)
	if err != nil {
		return false, fmt.Errorf("check run cancellation: %w", err)
	}
	if cancelled {
		return false, domain.ErrRunCancelled
	}
	var unfinished int
	err = t.tx.QueryRow(ctx, `SELECT count(*) FROM processing.runs WHERE state NOT IN ('completed', 'cancelled')`).Scan(&unfinished)
	if err != nil {
		return false, fmt.Errorf("count unfinished runs: %w", err)
	}
	if unfinished >= domain.MaxUnfinishedRuns {
		return false, domain.ErrBacklogFull
	}
	_, err = t.tx.Exec(
		ctx,
		`
			INSERT INTO processing.runs (run_id, item_id, generation, operation, state, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'pending', $5, $6)
		`,
		run.ID(),
		run.ItemID(),
		run.Generation(),
		run.Operation(),
		run.CreatedAt(),
		run.UpdatedAt(),
	)
	if err != nil {
		return false, fmt.Errorf("insert processing run: %w", err)
	}
	return true, nil
}

func (t *Tx) existingRun(ctx context.Context, run domain.Run) (bool, error) {
	var id, itemID uuid.UUID
	var generation int64
	var operation string
	rows, err := t.tx.Query(ctx, `
		SELECT run_id, item_id, generation, operation
		FROM processing.runs
		WHERE run_id = $1 OR (item_id = $2 AND generation = $3 AND operation = $4)
	`, run.ID(), run.ItemID(), run.Generation(), run.Operation())
	if err != nil {
		return false, fmt.Errorf("query run identity: %w", err)
	}
	defer rows.Close()
	exists := false
	for rows.Next() {
		if err := rows.Scan(&id, &itemID, &generation, &operation); err != nil {
			return false, fmt.Errorf("scan run identity: %w", err)
		}
		if id != run.ID() || itemID != run.ItemID() || generation != run.Generation() || operation != run.Operation() {
			return false, domain.ErrRunConflict
		}
		exists = true
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read run identity: %w", err)
	}
	return exists, nil
}

func (t *Tx) BindExtractJob(ctx context.Context, runID uuid.UUID, jobID int64) error {
	if runID == uuid.Nil() || jobID <= 0 {
		return domain.ErrInvalidRun
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()

	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return err
	}
	if cancellationErr := t.checkRunCancellation(ctx, run); cancellationErr != nil {
		return cancellationErr
	}
	changed, err := run.BindJob(domain.PhaseExtract, jobID, time.Now().UTC())
	if errors.Is(err, domain.ErrStaleAttempt) {
		return pgx.ErrNoRows
	}
	if err != nil || !changed {
		return err
	}
	if candidateErr := t.checkQueuedJob(ctx, run.ID(), domain.PhaseExtract, jobID); candidateErr != nil {
		return candidateErr
	}
	_, err = t.tx.Exec(
		ctx,
		`
			UPDATE processing.runs
			SET extract_job_id = $2, updated_at = GREATEST(updated_at, now())
			WHERE run_id = $1
		`,
		runID,
		jobID,
	)
	if err != nil {
		return fmt.Errorf("bind extract job: %w", err)
	}
	return nil
}
