package postgres

import (
	"context"
	"errors"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func (t *Tx) InsertExtract(ctx context.Context, runID uuid.UUID) (int64, error) {
	return t.repo.queue.InsertExtract(ctx, t.tx, runID)
}

func (t *Tx) InsertDelivery(ctx context.Context, runID uuid.UUID) (int64, error) {
	return t.repo.queue.InsertDelivery(ctx, t.tx, runID)
}

func (t *Tx) CompleteJob(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
) error {
	return t.repo.queue.Complete(ctx, t.tx, runID, phase, execution)
}

func (t *Tx) CancelJob(
	ctx context.Context,
	runID uuid.UUID,
	phase domain.Phase,
	jobID int64,
) error {
	if runID == uuid.Nil() || jobID <= 0 || (phase != domain.PhaseExtract && phase != domain.PhaseDeliver) {
		return domain.ErrInvalidAttempt
	}
	_, err := t.lockNativeJobState(ctx, runID, phase, jobID)
	if errors.Is(err, pgx.ErrNoRows) ||
		errors.Is(err, domain.ErrInvalidNativeJobIdentity) ||
		errors.Is(err, domain.ErrJobRunnable) {
		return nil
	}
	if err != nil {
		return err
	}
	return t.repo.queue.CancelJob(ctx, t.tx, jobID)
}
