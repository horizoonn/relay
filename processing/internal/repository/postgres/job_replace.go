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

func (t *Tx) LockJobReplacement(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	expectedJobID int64,
) error {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	_, err := t.lockJobReplacement(ctx, runID, phase, expectedJobID)
	return err
}

func (t *Tx) ReplaceJob(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	expectedJobID, newJobID int64,
	now time.Time,
) error {
	if newJobID <= 0 || newJobID == expectedJobID {
		return domain.ErrInvalidAttempt
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockJobReplacement(ctx, runID, phase, expectedJobID)
	if err != nil {
		return err
	}
	if candidateErr := t.checkQueuedJob(ctx, run.ID(), phase, newJobID); candidateErr != nil {
		return candidateErr
	}
	if replacementErr := run.ReplaceJob(phase, expectedJobID, newJobID, now); replacementErr != nil {
		return replacementErr
	}
	_, err = t.tx.Exec(ctx, `UPDATE processing.runs SET extract_job_id=NULLIF($2::bigint,0),delivery_job_id=NULLIF($3::bigint,0),
 attempt_token=NULL,attempt_phase=NULL,execution_job_id=NULL,execution_attempt=NULL,execution_attempted_at=NULL,
 operation_started=false,updated_at=$4 WHERE run_id=$1`, run.ID(), run.ExtractJobID(), run.DeliveryJobID(), run.UpdatedAt())
	if err != nil {
		return fmt.Errorf("replace processing job reference: %w", err)
	}
	return nil
}

func (t *Tx) lockJobReplacement(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	expectedJobID int64,
) (domain.Run, error) {
	if runID == uuid.Nil() || expectedJobID < 0 || (phase != domain.PhaseExtract && phase != domain.PhaseDeliver) {
		return domain.Run{}, domain.ErrInvalidAttempt
	}
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return domain.Run{}, err
	}
	if err := run.CheckJobReplacement(phase, expectedJobID); err != nil {
		return domain.Run{}, err
	}
	if recoveryErr := t.checkRecoverableJob(ctx, run, phase, expectedJobID); recoveryErr != nil {
		return domain.Run{}, recoveryErr
	}
	if phase == domain.PhaseDeliver {
		if _, err := t.GetResult(ctx, run.ID()); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = domain.ErrCorruptResult
			}
			return domain.Run{}, err
		}
	}
	return run, nil
}

func (t *Tx) lockNativeJobState(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	jobID int64,
) (string, error) {
	var state, kind, queue, argRunID string
	var cancellation bool
	err := t.tx.QueryRow(ctx, `SELECT state,kind,queue,coalesce(args->>'run_id',''),metadata ? 'cancel_attempted_at'
 FROM processing.river_job WHERE id=$1 FOR UPDATE`, jobID).Scan(&state, &kind, &queue, &argRunID, &cancellation)
	if err != nil {
		return "", fmt.Errorf("lock replacement native job: %w", err)
	}
	wantKind, wantQueue := "extract_web", "extract"
	if phase == domain.PhaseDeliver {
		wantKind, wantQueue = "deliver_result", "deliver"
	}
	if kind != wantKind || queue != wantQueue || argRunID != runID.String() {
		return "", errors.Join(domain.ErrStaleExecution, domain.ErrInvalidNativeJobIdentity)
	}
	if cancellation && state != "completed" && state != "cancelled" && state != "discarded" {
		return "", domain.ErrJobRunnable
	}
	return state, nil
}

func (t *Tx) checkRecoverableJob(
	ctx context.Context,
	run domain.Run,
	phase domain.Phase,
	expectedJobID int64,
) error {
	if cancellationErr := t.checkRunCancellation(ctx, run); cancellationErr != nil {
		return cancellationErr
	}
	if expectedJobID != 0 {
		state, nativeErr := t.lockNativeJobState(ctx, run.ID(), phase, expectedJobID)
		if nativeErr != nil && !errors.Is(nativeErr, pgx.ErrNoRows) {
			return nativeErr
		}
		if nativeErr == nil {
			switch state {
			case "completed", "cancelled", "discarded":
			case "available", "pending", "running", "retryable", "scheduled":
				return domain.ErrJobRunnable
			default:
				return domain.ErrStaleExecution
			}
		}
	}
	return nil
}

func (t *Tx) checkQueuedJob(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	jobID int64,
) error {
	state, err := t.lockNativeJobState(ctx, runID, phase, jobID)
	if err != nil {
		return err
	}
	switch state {
	case "available", "pending", "retryable", "scheduled":
		return nil
	default:
		return domain.ErrStaleExecution
	}
}
