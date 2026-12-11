package riverqueue

import (
	"context"
	"encoding/json/v2"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/horizoonn/relay/processing/internal/domain"
)

const executionMetadataKey = "relay_execution"

type executionStamp struct {
	Attempt     int       `json:"attempt"`
	AttemptedAt time.Time `json:"attempted_at"`
}

func StampExecution(ctx context.Context, execution domain.Execution) error {
	if err := execution.Validate(); err != nil {
		return err
	}
	return river.MetadataSet(ctx, executionMetadataKey, executionStamp{
		Attempt:     execution.Attempt,
		AttemptedAt: execution.AttemptedAt,
	})
}

// ExecutionDriver adds only execution fencing to River v0.49 state reports.
// All scheduling mutations remain SDK operations. River's driver API is unstable;
// upgrades require the real two-worker takeover/completion regression tests.
type ExecutionDriver struct {
	*riverpgxv5.Driver
	pool *pgxpool.Pool
}

func NewExecutionDriver(pool *pgxpool.Pool) *ExecutionDriver {
	return &ExecutionDriver{
		Driver: riverpgxv5.New(pool),
		pool:   pool,
	}
}

func (d *ExecutionDriver) GetExecutor() riverdriver.Executor {
	return &executionExecutor{
		Executor: d.Driver.GetExecutor(),
		driver:   d,
	}
}

func (d *ExecutionDriver) UnwrapExecutor(tx pgx.Tx) riverdriver.ExecutorTx {
	return &executionTx{
		ExecutorTx: d.Driver.UnwrapExecutor(tx),
		tx:         tx,
	}
}

type executionExecutor struct {
	riverdriver.Executor
	driver *ExecutionDriver
}

func (e *executionExecutor) JobSetStateIfRunningMany(
	ctx context.Context,
	params *riverdriver.JobSetStateIfRunningManyParams,
) ([]*rivertype.JobRow, error) {
	var rows []*rivertype.JobRow
	err := pgx.BeginTxFunc(ctx, e.driver.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		rows, err = e.driver.UnwrapExecutor(tx).JobSetStateIfRunningMany(ctx, params)
		return err
	})
	return rows, err
}

type executionTx struct {
	riverdriver.ExecutorTx
	tx pgx.Tx
}

func (t *executionTx) JobSetStateIfRunningMany(
	ctx context.Context,
	p *riverdriver.JobSetStateIfRunningManyParams,
) ([]*rivertype.JobRow, error) {
	if p.Schema != Schema {
		return nil, errors.New("unexpected River execution schema")
	}
	if !validReportShape(p) {
		return nil, errors.New("invalid River state report")
	}
	n := len(p.ID)
	indices := make([]int, n)
	for i := range indices {
		indices[i] = i
	}
	sort.Slice(indices, func(i, j int) bool { return p.ID[indices[i]] < p.ID[indices[j]] })
	keep := make([]bool, n)
	for _, i := range indices {
		var stampEnvelope struct {
			Execution *executionStamp `json:"relay_execution"`
		}
		if len(p.MetadataUpdates[i]) > 0 {
			if err := json.Unmarshal(p.MetadataUpdates[i], &stampEnvelope); err != nil {
				return nil, errors.New("invalid River execution metadata")
			}
		}
		if stampEnvelope.Execution == nil {
			keep[i] = true
			continue
		}
		var state string
		var attempt int
		var attemptedAt *time.Time
		err := t.tx.QueryRow(
			ctx,
			`SELECT state::text,attempt,attempted_at FROM processing.river_job WHERE id=$1 FOR UPDATE`,
			p.ID[i],
		).Scan(&state, &attempt, &attemptedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		stamp := stampEnvelope.Execution
		keep[i] = state != "running" || (attempt == stamp.Attempt && attemptedAt != nil && attemptedAt.Equal(stamp.AttemptedAt))
	}
	filtered := &riverdriver.JobSetStateIfRunningManyParams{
		Schema: p.Schema,
		Now:    p.Now,
	}
	for i, ok := range keep {
		if ok {
			filtered.ID = append(filtered.ID, p.ID[i])
			filtered.Attempt = append(filtered.Attempt, p.Attempt[i])
			filtered.ErrData = append(filtered.ErrData, p.ErrData[i])
			filtered.FinalizedAt = append(filtered.FinalizedAt, p.FinalizedAt[i])
			filtered.MetadataDoMerge = append(filtered.MetadataDoMerge, p.MetadataDoMerge[i])
			filtered.MetadataUpdates = append(filtered.MetadataUpdates, p.MetadataUpdates[i])
			filtered.ScheduledAt = append(filtered.ScheduledAt, p.ScheduledAt[i])
			filtered.State = append(filtered.State, p.State[i])
		}
	}
	if len(filtered.ID) == 0 {
		return nil, nil
	}
	return t.ExecutorTx.JobSetStateIfRunningMany(ctx, filtered)
}

func validReportShape(p *riverdriver.JobSetStateIfRunningManyParams) bool {
	n := len(p.ID)
	return len(p.Attempt) == n &&
		len(p.ErrData) == n &&
		len(p.FinalizedAt) == n &&
		len(p.MetadataDoMerge) == n &&
		len(p.MetadataUpdates) == n &&
		len(p.ScheduledAt) == n &&
		len(p.State) == n
}
