package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) ReserveAttempt(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
	contentAttempt int64,
) (domain.Run, domain.Attempt, error) {
	if runID == uuid.Nil() ||
		(phase != domain.PhaseExtract && phase != domain.PhaseDeliver) ||
		execution.Validate() != nil ||
		contentAttempt < 0 {
		return domain.Run{}, domain.Attempt{}, domain.ErrInvalidAttempt
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockExecution(ctx, runID, phase, execution)
	if err != nil {
		return domain.Run{}, domain.Attempt{}, err
	}
	attempt, changed, err := run.ReserveAttempt(phase, execution, contentAttempt, uuid.New(), time.Now().UTC())
	if err != nil || !changed {
		return run, attempt, err
	}
	_, err = t.tx.Exec(
		ctx,
		`
			UPDATE processing.runs
			SET attempt_no = $2, attempt_token = $3, attempt_phase = $4,
				execution_job_id = $5, execution_attempt = $6, execution_attempted_at = $7,
				operation_started = $8, updated_at = GREATEST(updated_at, now())
			WHERE run_id = $1
		`,
		runID,
		attempt.Number,
		attempt.Token,
		phase,
		execution.JobID,
		execution.Attempt,
		execution.AttemptedAt,
		run.OperationStarted(),
	)
	if err != nil {
		return domain.Run{}, domain.Attempt{}, fmt.Errorf("reserve processing attempt: %w", err)
	}
	return run, attempt, nil
}

func (t *Tx) lockExecution(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
) (domain.Run, error) {
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return domain.Run{}, err
	}
	if err := t.checkExecution(ctx, run, phase, execution); err != nil {
		return domain.Run{}, err
	}
	return run, nil
}

func (t *Tx) checkExecution(
	ctx context.Context,
	run domain.Run,
	phase domain.Phase,
	execution domain.Execution,
) error {
	if cancellationErr := t.checkRunCancellation(ctx, run); cancellationErr != nil {
		return cancellationErr
	}
	if err := run.CheckExecution(phase, execution); err != nil {
		return err
	}
	kind, queue := "extract_web", "extract"
	if phase == domain.PhaseDeliver {
		kind, queue = "deliver_result", "deliver"
	}
	return t.checkRiverExecution(ctx, run.ID(), kind, queue, execution)
}

func (t *Tx) checkRiverExecution(
	ctx context.Context,
	runID uuid.UUID,
	kind, queue string,
	execution domain.Execution,
) error {
	var attempt int
	var attemptedAt pgtype.Timestamptz
	var state, actualKind, actualQueue, argRunID string
	var cancelRequested bool
	err := t.tx.QueryRow(
		ctx,
		`
			SELECT state, attempt, attempted_at, kind, queue,
				coalesce(args->>'run_id', ''), metadata ? 'cancel_attempted_at'
			FROM processing.river_job
			WHERE id = $1
			FOR UPDATE
		`,
		execution.JobID,
	).Scan(
		&state,
		&attempt,
		&attemptedAt,
		&actualKind,
		&actualQueue,
		&argRunID,
		&cancelRequested,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrStaleExecution
	}
	if err != nil {
		return fmt.Errorf("lock River execution: %w", err)
	}
	if state != "running" ||
		cancelRequested ||
		actualKind != kind ||
		actualQueue != queue ||
		argRunID != runID.String() ||
		attempt != execution.Attempt ||
		!attemptedAt.Valid ||
		!attemptedAt.Time.Equal(execution.AttemptedAt) {
		return domain.ErrStaleExecution
	}
	return nil
}

func (t *Tx) lockAttempt(ctx context.Context, attempt domain.Attempt) (domain.Run, error) {
	if err := attempt.Validate(); err != nil {
		return domain.Run{}, err
	}
	run, err := t.lockExecution(ctx, attempt.RunID, attempt.Phase, attempt.Execution)
	if err != nil {
		return domain.Run{}, err
	}
	if !run.ActiveAttempt().Equal(attempt) {
		return domain.Run{}, domain.ErrStaleAttempt
	}
	return run, nil
}
