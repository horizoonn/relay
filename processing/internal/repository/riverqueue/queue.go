package riverqueue

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const Schema = "processing"

type ExtractArgs struct {
	RunID uuid.UUID `json:"run_id"`
}

func (ExtractArgs) Kind() string { return domain.OperationExtractWeb }

type Queue struct{ client *river.Client[pgx.Tx] }

func New(pool *pgxpool.Pool) (*Queue, error) {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: Schema})
	if err != nil {
		return nil, fmt.Errorf("create River insert client: %w", err)
	}
	return &Queue{client: client}, nil
}

func (q *Queue) InsertExtract(ctx context.Context, tx pgx.Tx, runID uuid.UUID) (int64, error) {
	if runID == uuid.Nil() {
		return 0, domain.ErrInvalidRun
	}
	inserted, err := q.client.InsertTx(ctx, tx, ExtractArgs{RunID: runID}, &river.InsertOpts{
		Queue:      "extract",
		UniqueOpts: activeUniqueOpts(),
	})
	if err != nil {
		return 0, fmt.Errorf("insert extract job: %w", err)
	}
	return inserted.Job.ID, nil
}

type DeliverArgs struct {
	RunID uuid.UUID `json:"run_id"`
}

func (DeliverArgs) Kind() string { return "deliver_result" }

func (q *Queue) InsertDelivery(ctx context.Context, tx pgx.Tx, runID uuid.UUID) (int64, error) {
	if runID == uuid.Nil() {
		return 0, domain.ErrInvalidRun
	}
	inserted, err := q.client.InsertTx(ctx, tx, DeliverArgs{RunID: runID}, &river.InsertOpts{
		Queue:      "deliver",
		UniqueOpts: activeUniqueOpts(),
	})
	if err != nil {
		return 0, fmt.Errorf("insert delivery job: %w", err)
	}
	return inserted.Job.ID, nil
}

func (q *Queue) CancelJob(ctx context.Context, tx pgx.Tx, jobID int64) error {
	if jobID <= 0 {
		return domain.ErrInvalidAttempt
	}
	_, err := q.client.JobCancelTx(ctx, tx, jobID)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cancel River job: %w", err)
	}
	return nil
}

func activeUniqueOpts() river.UniqueOpts {
	return river.UniqueOpts{
		ByArgs: true,
		ByState: []rivertype.JobState{
			rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
			rivertype.JobStateRetryable, rivertype.JobStateScheduled,
		},
	}
}
