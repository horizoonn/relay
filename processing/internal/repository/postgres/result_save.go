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
		`
			UPDATE processing.runs
			SET state = $2, result_id = $3, result_hash = $4, result_outcome = $5, updated_at = $6
			WHERE run_id = $1
		`,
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
		`
			UPDATE processing.runs
			SET delivery_job_id = $2, updated_at = GREATEST(updated_at, now())
			WHERE run_id = $1
		`,
		run.ID(),
		jobID,
	)
	if err != nil {
		return fmt.Errorf("bind delivery job: %w", err)
	}
	return nil
}

func (t *Tx) PrepareExhaustedFetch(
	ctx context.Context, run domain.Run, expectedJobID int64, resultID uuid.UUID, now time.Time,
) (func(int64, time.Time) error, error) {
	payload, hash, err := EncodeResult(domain.RecoveryFailureResult())
	if err != nil {
		return nil, err
	}
	current := run
	changed, err := run.RecoverExhaustedFetch(expectedJobID, resultID, hash, now)
	if err != nil {
		return nil, err
	}
	if !changed {
		if run.State() == domain.RunResultPending {
			_, err = t.GetResult(ctx, run.ID())
		}
		return nil, err
	}
	if err := t.checkRecoverableJob(ctx, current, domain.PhaseExtract, expectedJobID); err != nil {
		return nil, err
	}
	if now.Before(run.CreatedAt()) {
		now = run.CreatedAt()
	}
	if err := t.insertResult(ctx, run.ID(), resultID, payload, hash, now); err != nil {
		return nil, err
	}
	return func(jobID int64, at time.Time) error {
		if _, err := run.BindRecoveredDelivery(resultID, hash, jobID, at); err != nil {
			return err
		}
		if err := t.checkRunCancellation(ctx, run); err != nil {
			return err
		}
		if err := t.checkQueuedJob(ctx, run.ID(), domain.PhaseDeliver, jobID); err != nil {
			return err
		}
		const query = `
			UPDATE processing.runs AS r
			SET state = 'result_pending', result_id = $2, result_hash = $3, result_outcome = 'failed',
				delivery_job_id = $4, updated_at = $5, attempt_token = NULL, attempt_phase = NULL,
				execution_job_id = NULL, execution_attempt = NULL, execution_attempted_at = NULL,
				operation_started = false
			FROM processing.results AS s
			WHERE r.run_id = $1 AND r.state = 'pending' AND r.result_id IS NULL
				AND COALESCE(r.extract_job_id, 0) = $6 AND r.fetch_attempts = $7
				AND s.run_id = r.run_id AND s.result_id = $2
				AND s.payload_hash = $3 AND s.quarantined_at IS NULL
		`
		tag, err := t.tx.Exec(ctx, query, run.ID(), resultID, hash[:], jobID,
			run.UpdatedAt(), expectedJobID, domain.MaxFetchAttempts)
		if err != nil {
			return fmt.Errorf("bind exhausted fetch result: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return domain.ErrResultConflict
		}
		return nil
	}, nil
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
		`
			INSERT INTO processing.results (run_id, result_id, schema_version, payload, payload_hash, created_at)
			VALUES ($1, $2, 1, $3, $4, $5)
		`,
		runID,
		resultID,
		payload,
		hash[:],
		createdAt,
	)
	if err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
			return domain.ErrResultConflict
		}
		return fmt.Errorf("persist processing result: %w", err)
	}
	return nil
}
