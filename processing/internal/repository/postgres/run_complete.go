package postgres

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) CompleteRun(
	ctx context.Context,
	attempt domain.Attempt,
	resultID uuid.UUID,
	hash [32]byte,
	completedAt time.Time,
) (bool, error) {
	if err := attempt.Validate(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.LockRun(ctx, attempt.RunID)
	if err != nil {
		return false, err
	}
	current := run
	completed, err := run.Complete(attempt, resultID, hash, completedAt)
	if err != nil {
		return false, err
	}
	if !completed {
		return false, nil
	}
	if fenceErr := t.checkExecution(ctx, current, attempt.Phase, attempt.Execution); fenceErr != nil {
		return false, fenceErr
	}
	if err := t.persistTerminal(ctx, run); err != nil {
		return false, err
	}
	return true, nil
}

func (t *Tx) CompleteAcknowledged(
	ctx context.Context,
	attempt domain.Attempt,
	receipt domain.Receipt,
	at time.Time,
) error {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockAttempt(ctx, attempt)
	if err != nil {
		return err
	}
	if ackErr := run.CompleteAcknowledged(attempt, receipt.ID, receipt.Hash, receipt.Outcome, at); ackErr != nil {
		return ackErr
	}
	return t.persistCompletedReceipt(ctx, run)
}

func (t *Tx) CompleteReconciled(
	ctx context.Context,
	runID uuid.UUID,
	receipt domain.Receipt,
	now time.Time,
) error {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return err
	}
	if err = run.ReconcileReceipt(receipt.ID, receipt.Hash, receipt.Outcome, now); err != nil {
		return err
	}
	return t.persistCompletedReceipt(ctx, run)
}

func (t *Tx) persistCompletedReceipt(ctx context.Context, run domain.Run) error {
	const query = `
		UPDATE processing.runs
		SET result_id = $2, result_hash = $3, result_outcome = $4,
		    state = 'completed', completed_at = $5, updated_at = $6
		WHERE run_id = $1
	`
	resultHash := run.ResultHash()
	_, err := t.tx.Exec(
		ctx,
		query,
		run.ID(),
		run.ResultID(),
		resultHash[:],
		run.ResultOutcome(),
		run.CompletedAt(),
		run.UpdatedAt(),
	)
	if err != nil {
		return fmt.Errorf("record completed receipt: %w", err)
	}
	if _, err := t.tx.Exec(ctx, `DELETE FROM processing.results WHERE run_id=$1`, run.ID()); err != nil {
		return fmt.Errorf("clean completed payload: %w", err)
	}
	return nil
}
