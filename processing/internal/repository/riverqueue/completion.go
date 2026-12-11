package riverqueue

import (
	"context"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

// ctx must be derived from the River Worker.Work context (carrying River's
// client reference for river.JobCompleteTx); passing a detached background
// context will fail.
func (q *Queue) Complete(
	ctx context.Context,
	tx pgx.Tx,
	id uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
) error {
	row := &rivertype.JobRow{
		ID:    execution.JobID,
		State: rivertype.JobStateRunning,
	}
	if phase == domain.PhaseExtract {
		_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, &river.Job[ExtractArgs]{
			JobRow: row,
			Args:   ExtractArgs{RunID: id},
		})
		return err
	}
	_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, &river.Job[DeliverArgs]{
		JobRow: row,
		Args:   DeliverArgs{RunID: id},
	})
	return err
}
