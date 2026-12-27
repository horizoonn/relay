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

func (t *Tx) RepairJob(ctx context.Context, run domain.Run, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	var bind func(int64, time.Time) error
	var err error
	insert := t.InsertDelivery
	switch {
	case run.State() == domain.RunResultPending:
		bind, err = t.PrepareJobReplacement(ctx, run, domain.PhaseDeliver, run.DeliveryJobID())
	case run.State() == domain.RunPending && run.FetchAttempts() >= domain.MaxFetchAttempts:
		bind, err = t.PrepareExhaustedFetch(ctx, run, run.ExtractJobID(), uuid.New(), now)
	default:
		bind, err = t.PrepareJobReplacement(ctx, run, domain.PhaseExtract, run.ExtractJobID())
		insert = t.InsertExtract
	}
	if err != nil || bind == nil {
		return false, err
	}
	jobID, err := insert(ctx, run.ID())
	if err != nil {
		return false, err
	}
	if err := bind(jobID, now); err != nil {
		return false, err
	}
	return true, nil
}

func (t *Tx) PrepareJobReplacement(
	ctx context.Context, run domain.Run, phase domain.Phase, expectedJobID int64,
) (func(int64, time.Time) error, error) {
	if err := run.CheckJobReplacement(phase, expectedJobID); err != nil {
		return nil, err
	}
	if recoveryErr := t.checkRecoverableJob(ctx, run, phase, expectedJobID); recoveryErr != nil {
		return nil, recoveryErr
	}
	if phase == domain.PhaseDeliver {
		if _, err := t.GetResult(ctx, run.ID()); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = domain.ErrCorruptResult
			}
			return nil, err
		}
	}
	return func(newJobID int64, now time.Time) error {
		if newJobID <= 0 || newJobID == expectedJobID {
			return domain.ErrInvalidAttempt
		}
		if candidateErr := t.checkQueuedJob(ctx, run.ID(), phase, newJobID); candidateErr != nil {
			return candidateErr
		}
		if replacementErr := run.ReplaceJob(phase, expectedJobID, newJobID, now); replacementErr != nil {
			return replacementErr
		}
		const query = `
			UPDATE processing.runs
			SET extract_job_id = NULLIF($2::bigint, 0), delivery_job_id = NULLIF($3::bigint, 0),
				attempt_token = NULL, attempt_phase = NULL, execution_job_id = NULL,
				execution_attempt = NULL, execution_attempted_at = NULL,
				operation_started = false, updated_at = $4
			WHERE run_id = $1 AND state = $5
				AND COALESCE(CASE WHEN state = 'pending' THEN extract_job_id ELSE delivery_job_id END, 0) = $6
		`
		tag, err := t.tx.Exec(ctx, query, run.ID(), run.ExtractJobID(), run.DeliveryJobID(),
			run.UpdatedAt(), run.State(), expectedJobID)
		if err != nil {
			return fmt.Errorf("replace processing job reference: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return domain.ErrStaleExecution
		}
		return nil
	}, nil
}

func (t *Tx) lockNativeJobState(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	jobID int64,
) (string, error) {
	var state, kind, queue, argRunID string
	var cancellation bool
	err := t.tx.QueryRow(ctx, `
		SELECT state, kind, queue, coalesce(args->>'run_id', ''), metadata ? 'cancel_attempted_at'
		FROM processing.river_job
		WHERE id = $1
		FOR UPDATE
	`, jobID).Scan(&state, &kind, &queue, &argRunID, &cancellation)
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
