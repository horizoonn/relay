package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) RecordResultRejection(ctx context.Context, attempt domain.Attempt) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockAttempt(ctx, attempt)
	if err != nil {
		return 0, err
	}
	if attempt.Phase != domain.PhaseDeliver || !run.OperationStarted() || run.State() != domain.RunResultPending {
		return 0, domain.ErrStaleAttempt
	}
	const query = `
		UPDATE processing.results
		SET rejection_count = rejection_count + 1,
			quarantined_at = CASE WHEN rejection_count + 1 >= $3 THEN now() END
		WHERE run_id = $1 AND result_id = $2 AND quarantined_at IS NULL
		RETURNING rejection_count
	`
	var count int
	if err := t.tx.QueryRow(ctx, query, run.ID(), run.ResultID(), domain.MaxResultRejections).Scan(&count); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			var quarantined bool
			checkErr := t.tx.QueryRow(
				ctx,
				`SELECT quarantined_at IS NOT NULL FROM processing.results WHERE run_id = $1 AND result_id = $2`,
				run.ID(),
				run.ResultID(),
			).Scan(&quarantined)
			if errors.Is(checkErr, pgx.ErrNoRows) {
				return 0, domain.ErrCorruptResult
			}
			if checkErr != nil {
				return 0, fmt.Errorf("check processing result quarantine: %w", checkErr)
			}
			if quarantined {
				return 0, domain.ErrResultQuarantined
			}
			return 0, domain.ErrCorruptResult
		}
		return 0, fmt.Errorf("record processing result rejection: %w", err)
	}
	return count, nil
}
