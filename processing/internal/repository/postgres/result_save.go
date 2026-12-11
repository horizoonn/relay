package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) SaveResult(
	ctx context.Context,
	attempt domain.Attempt,
	resultID uuid.UUID,
	result domain.Result,
	createdAt time.Time,
) (bool, error) {
	payload, hash, err := EncodeResult(result)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockAttempt(ctx, attempt)
	if err != nil {
		return false, err
	}
	changed, err := run.AcceptResult(attempt, resultID, hash, result.Outcome, createdAt)
	if err != nil {
		return false, err
	}
	if !changed {
		if _, readErr := t.GetResult(ctx, run.ID()); readErr != nil {
			return false, readErr
		}
		return false, nil
	}
	if createdAt.Before(run.CreatedAt()) {
		createdAt = run.CreatedAt()
	}
	if persistErr := t.insertResult(ctx, run.ID(), resultID, payload, hash, createdAt); persistErr != nil {
		return false, persistErr
	}
	_, err = t.tx.Exec(
		ctx,
		`UPDATE processing.runs SET state=$2,result_id=$3,result_hash=$4,result_outcome=$5,updated_at=$6 WHERE run_id=$1`,
		run.ID(),
		run.State(),
		run.ResultID(),
		hash[:],
		run.ResultOutcome(),
		run.UpdatedAt(),
	)
	if err != nil {
		return false, fmt.Errorf("record result receipt: %w", err)
	}
	return true, nil
}

func (t *Tx) BindDeliveryJob(ctx context.Context, attempt domain.Attempt, jobID int64) error {
	if jobID <= 0 || attempt.Phase != domain.PhaseExtract {
		return domain.ErrInvalidAttempt
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockAttempt(ctx, attempt)
	if err != nil {
		return err
	}
	changed, err := run.BindJob(domain.PhaseDeliver, jobID, time.Now().UTC())
	if err != nil || !changed {
		return err
	}
	if candidateErr := t.checkQueuedJob(ctx, run.ID(), domain.PhaseDeliver, jobID); candidateErr != nil {
		return candidateErr
	}
	_, err = t.tx.Exec(
		ctx,
		`UPDATE processing.runs SET delivery_job_id=$2,updated_at=GREATEST(updated_at,now()) WHERE run_id=$1`,
		run.ID(),
		jobID,
	)
	if err != nil {
		return fmt.Errorf("bind delivery job: %w", err)
	}
	return nil
}

func (t *Tx) SaveExhaustedFetchResult(
	ctx context.Context,
	runID uuid.UUID,
	expectedJobID int64,
	resultID uuid.UUID,
	now time.Time,
) (bool, error) {
	if runID == uuid.Nil() {
		return false, domain.ErrInvalidRun
	}
	payload, hash, err := EncodeResult(domain.RecoveryFailureResult())
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return false, err
	}
	current := run
	changed, err := run.RecoverExhaustedFetch(expectedJobID, resultID, hash, now)
	if err != nil {
		return false, err
	}
	if !changed {
		if run.State() == domain.RunResultPending {
			if _, readErr := t.GetResult(ctx, run.ID()); readErr != nil {
				return false, readErr
			}
		}
		return false, nil
	}
	if recoveryErr := t.checkRecoverableJob(ctx, current, domain.PhaseExtract, expectedJobID); recoveryErr != nil {
		return false, recoveryErr
	}
	resultCreatedAt := now
	if resultCreatedAt.Before(run.CreatedAt()) {
		resultCreatedAt = run.CreatedAt()
	}
	if persistErr := t.insertResult(ctx, run.ID(), resultID, payload, hash, resultCreatedAt); persistErr != nil {
		return false, persistErr
	}
	_, err = t.tx.Exec(ctx, `UPDATE processing.runs SET state='result_pending',result_id=$2,result_hash=$3,result_outcome='failed',
 attempt_token=NULL,attempt_phase=NULL,execution_job_id=NULL,execution_attempt=NULL,execution_attempted_at=NULL,
 operation_started=false,updated_at=$4 WHERE run_id=$1`, run.ID(), resultID, hash[:], run.UpdatedAt())
	if err != nil {
		return false, fmt.Errorf("record exhausted fetch result: %w", err)
	}
	return true, nil
}

func (t *Tx) BindRecoveredDeliveryJob(
	ctx context.Context,
	runID, resultID uuid.UUID,
	hash [32]byte,
	jobID int64,
) error {
	if runID == uuid.Nil() || resultID == uuid.Nil() || jobID <= 0 {
		return domain.ErrInvalidAttempt
	}
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.LockRun(ctx, runID)
	if err != nil {
		return err
	}
	if _, bindErr := run.BindRecoveredDelivery(resultID, hash, jobID, time.Now().UTC()); bindErr != nil {
		return bindErr
	}
	_, expectedHash, encodeErr := EncodeResult(domain.RecoveryFailureResult())
	if encodeErr != nil {
		return encodeErr
	}
	if hash != expectedHash {
		return domain.ErrResultConflict
	}
	if cancellationErr := t.checkRunCancellation(ctx, run); cancellationErr != nil {
		return cancellationErr
	}
	if _, readErr := t.GetResult(ctx, run.ID()); readErr != nil {
		return readErr
	}
	if candidateErr := t.checkQueuedJob(ctx, run.ID(), domain.PhaseDeliver, jobID); candidateErr != nil {
		return candidateErr
	}
	_, err = t.tx.Exec(
		ctx,
		`UPDATE processing.runs SET delivery_job_id=$2,updated_at=GREATEST(updated_at,now()) WHERE run_id=$1`,
		run.ID(),
		jobID,
	)
	if err != nil {
		return fmt.Errorf("bind recovery delivery job: %w", err)
	}
	return nil
}

func (t *Tx) insertResult(
	ctx context.Context,
	runID, resultID uuid.UUID,
	payload []byte,
	hash [32]byte,
	createdAt time.Time,
) error {
	_, err := t.tx.Exec(
		ctx,
		`INSERT INTO processing.results(run_id,result_id,schema_version,payload,payload_hash,created_at) VALUES($1,$2,1,$3,$4,$5)`,
		runID,
		resultID,
		payload,
		hash[:],
		createdAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.ErrResultConflict
		}
		return fmt.Errorf("persist processing result: %w", err)
	}
	return nil
}
