package postgres

import (
	"context"
	"fmt"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) StartOperation(ctx context.Context, attempt domain.Attempt) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, t.repo.operationTimeout)
	defer cancel()
	run, err := t.lockAttempt(ctx, attempt)
	if err != nil {
		return false, err
	}
	started, err := run.StartOperation(attempt)
	if err != nil || !started {
		return false, err
	}
	_, err = t.tx.Exec(
		ctx,
		`
			UPDATE processing.runs
			SET operation_started = true, fetch_attempts = $2, delivery_attempts = $3,
				updated_at = GREATEST(updated_at, now())
			WHERE run_id = $1
		`,
		run.ID(),
		run.FetchAttempts(),
		run.DeliveryAttempts(),
	)
	if err != nil {
		return false, fmt.Errorf("charge processing dispatch: %w", err)
	}
	return true, nil
}
