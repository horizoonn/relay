package postgres

import (
	"context"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const runColumns = `
	run_id, item_id, generation, operation, state, extract_job_id, delivery_job_id,
	attempt_no, attempt_token, attempt_phase, execution_job_id, execution_attempt, execution_attempted_at,
	operation_started, fetch_attempts, delivery_attempts, result_id, result_hash, result_outcome,
	created_at, updated_at, completed_at
`

func (t *Tx) GetRun(ctx context.Context, runID uuid.UUID) (domain.Run, error) {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	return scanRun(t.tx.QueryRow(ctx, `SELECT `+runColumns+` FROM processing.runs WHERE run_id = $1`, runID))
}

func (t *Tx) LockRun(ctx context.Context, runID uuid.UUID) (domain.Run, error) {
	var itemID uuid.UUID
	if err := t.tx.QueryRow(ctx, `SELECT item_id FROM processing.runs WHERE run_id = $1`, runID).Scan(&itemID); err != nil {
		return domain.Run{}, fmt.Errorf("read run target: %w", err)
	}
	if err := t.lockItem(ctx, itemID); err != nil {
		return domain.Run{}, fmt.Errorf("lock run item: %w", err)
	}
	return scanRun(t.tx.QueryRow(ctx, `SELECT `+runColumns+` FROM processing.runs WHERE run_id = $1 FOR UPDATE`, runID))
}

func scanRun(row pgx.Row) (domain.Run, error) {
	var run domain.RunSnapshot
	var extractJob, deliveryJob, executionJob pgtype.Int8
	var executionAttempt pgtype.Int2
	var token, resultID pgtype.UUID
	var phase, outcome pgtype.Text
	var completed, attemptedAt pgtype.Timestamptz
	var hash []byte
	err := row.Scan(
		&run.ID,
		&run.ItemID,
		&run.Generation,
		&run.Operation,
		&run.State,
		&extractJob,
		&deliveryJob,
		&run.LastAttemptNumber,
		&token,
		&phase,
		&executionJob,
		&executionAttempt,
		&attemptedAt,
		&run.OperationStarted,
		&run.FetchAttempts,
		&run.DeliveryAttempts,
		&resultID,
		&hash,
		&outcome,
		&run.CreatedAt,
		&run.UpdatedAt,
		&completed,
	)
	if err != nil {
		return domain.Run{}, fmt.Errorf("read processing run: %w", err)
	}
	if extractJob.Valid {
		run.ExtractJobID = extractJob.Int64
	}
	if deliveryJob.Valid {
		run.DeliveryJobID = deliveryJob.Int64
	}
	if token.Valid || phase.Valid || executionJob.Valid || executionAttempt.Valid || attemptedAt.Valid {
		if !token.Valid || !phase.Valid || !executionJob.Valid || !executionAttempt.Valid || !attemptedAt.Valid {
			return domain.Run{}, domain.ErrInvalidRun
		}
		run.ActiveAttempt = domain.Attempt{
			RunID:  run.ID,
			Number: run.LastAttemptNumber,
			Token:  uuid.UUID(token.Bytes),
			Phase:  domain.Phase(phase.String),
			Execution: domain.Execution{
				JobID:       executionJob.Int64,
				Attempt:     int(executionAttempt.Int16),
				AttemptedAt: attemptedAt.Time,
			},
		}
	}
	if resultID.Valid {
		if len(hash) != 32 || !outcome.Valid {
			return domain.Run{}, domain.ErrInvalidRun
		}
		run.ResultID = uuid.UUID(resultID.Bytes)
		copy(run.ResultHash[:], hash)
		run.ResultOutcome = domain.Outcome(outcome.String)
	}
	if completed.Valid {
		run.CompletedAt = completed.Time
	}
	restored, err := domain.RestoreRun(run)
	if err != nil {
		return domain.Run{}, fmt.Errorf("restore processing run: %w", err)
	}
	return restored, nil
}
