package postgres

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

type cancellationRow struct {
	state, kind, queue, runID string
	requested                 bool
	err                       error
}

func (row cancellationRow) Scan(dest ...any) error {
	if row.err != nil {
		return row.err
	}
	*dest[0].(*string) = row.state
	*dest[1].(*string) = row.kind
	*dest[2].(*string) = row.queue
	*dest[3].(*string) = row.runID
	*dest[4].(*bool) = row.requested
	return nil
}

type cancellationTx struct {
	pgx.Tx
	row      cancellationRow
	sdkError error
	queries  int
}

func (tx *cancellationTx) Conn() *pgx.Conn { return nil }
func (tx *cancellationTx) QueryRow(context.Context, string, ...any) pgx.Row {
	tx.queries++
	if tx.queries == 1 {
		return tx.row
	}
	return cancellationRow{err: tx.sdkError}
}

func TestCancelJobValidatesNativeIdentity(t *testing.T) {
	t.Parallel()
	runID := uuid.New()
	backendError := errors.New("backend unavailable")
	for _, scenario := range []struct {
		name      string
		phase     domain.Phase
		change    func(*cancellationRow)
		wantSDK   bool
		wantError error
	}{
		{
			name:      "matching extract",
			phase:     domain.PhaseExtract,
			wantSDK:   true,
			wantError: backendError,
		},
		{
			name:      "matching delivery",
			phase:     domain.PhaseDeliver,
			change:    func(r *cancellationRow) { r.kind = "deliver_result"; r.queue = "deliver" },
			wantSDK:   true,
			wantError: backendError,
		},
		{
			name:   "foreign run",
			phase:  domain.PhaseExtract,
			change: func(r *cancellationRow) { r.runID = uuid.New().String() },
		},
		{
			name:   "wrong kind",
			phase:  domain.PhaseExtract,
			change: func(r *cancellationRow) { r.kind = "deliver_result" },
		},
		{
			name:   "wrong queue",
			phase:  domain.PhaseExtract,
			change: func(r *cancellationRow) { r.queue = "deliver" },
		},
		{
			name:   "missing history",
			phase:  domain.PhaseExtract,
			change: func(r *cancellationRow) { r.err = pgx.ErrNoRows },
		},
		{
			name:   "already requested",
			phase:  domain.PhaseExtract,
			change: func(r *cancellationRow) { r.requested = true },
		},
		{
			name:      "lookup failure",
			phase:     domain.PhaseExtract,
			change:    func(r *cancellationRow) { r.err = backendError },
			wantError: backendError,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			row := cancellationRow{
				state: "running",
				kind:  "extract_web",
				queue: "extract",
				runID: runID.String(),
			}
			if scenario.change != nil {
				scenario.change(&row)
			}
			pgTx := &cancellationTx{
				row:      row,
				sdkError: backendError,
			}
			queue, err := riverqueue.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			repo := NewRepository(nil, queue, time.Second)
			err = repo.WithTx(pgTx).CancelJob(t.Context(), runID, scenario.phase, 42)
			queries := 1
			if scenario.wantSDK {
				queries = 2
			}
			if !errors.Is(err, scenario.wantError) || pgTx.queries != queries {
				t.Fatalf("err=%v queries=%d, want err=%v queries=%d", err, pgTx.queries, scenario.wantError, queries)
			}
		})
	}
}
