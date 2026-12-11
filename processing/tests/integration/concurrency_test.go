//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func heldTransaction(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	return tx
}

func blockedOperation(
	t *testing.T,
	pool *pgxpool.Pool,
	first pgx.Tx,
	operation func(context.Context, pgx.Tx) error,
) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	blockerPID, waiterPID := first.Conn().PgConn().PID(), conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return operation(ctx, tx) })
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
		conn.Release()
	})
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
 WHERE pid=$1 AND datname=current_database() AND usename=current_user
 AND wait_event_type='Lock' AND $2::integer=ANY(pg_blocking_pids(pid)))`, waiterPID, blockerPID).Scan(&blocked)
		if err != nil {
			t.Fatal("inspect PostgreSQL lock wait", err)
		}
		if blocked {
			return done
		}
		select {
		case err := <-done:
			t.Fatalf("operation completed without waiting for its blocker: %v", err)
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("repository operation did not wait for the held transaction", ctx.Err())
		}
	}
}

func TestCancellationSerializesWithDispatchAndResult(t *testing.T) {
	for _, operation := range []string{"dispatch", "result"} {
		for _, cancellationFirst := range []bool{false, true} {
			order := "operation-first"
			if cancellationFirst {
				order = "cancellation-first"
			}
			t.Run(operation+"/"+order, func(t *testing.T) {
				pool, repo, _, run, execution := runningFixture(t)
				attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
				perform := func(ctx context.Context, tx pgx.Tx) error {
					if operation == "dispatch" {
						_, err := repo.WithTx(tx).StartOperation(ctx, attempt)
						return err
					}
					_, err := repo.WithTx(tx).SaveResult(ctx, attempt, uuid.New(), resultFixture(), time.Now().UTC())
					return err
				}
				cancelRun := func(ctx context.Context, tx pgx.Tx) error {
					now := time.Now().UTC()
					if err := repo.WithTx(tx).RecordCancellation(ctx, run.ItemID(), run.Generation(), now); err != nil {
						return err
					}
					_, err := repo.WithTx(tx).CancelDeletedRuns(ctx, run.ItemID(), 1, now)
					return err
				}
				firstCall, secondCall := perform, cancelRun
				if cancellationFirst {
					firstCall, secondCall = cancelRun, perform
				}
				first := heldTransaction(t, pool)
				if err := firstCall(t.Context(), first); err != nil {
					t.Fatal(err)
				}
				done := blockedOperation(t, pool, first, secondCall)
				if err := first.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				err := <-done
				if cancellationFirst && !errors.Is(err, domain.ErrRunCancelled) {
					t.Fatal("late operation was not fenced", err)
				}
				if !cancellationFirst && err != nil {
					t.Fatal(err)
				}
				var state string
				var payloads, fetches int
				if err := pool.QueryRow(
					t.Context(),
					`SELECT state,fetch_attempts,
 (SELECT count(*) FROM processing.results WHERE run_id=$1) FROM processing.runs WHERE run_id=$1`,
					run.ID(),
				).Scan(&state, &fetches, &payloads); err != nil {
					t.Fatal(err)
				}
				wantFetches := 0
				if operation == "dispatch" && !cancellationFirst {
					wantFetches = 1
				}
				if state != "cancelled" || payloads != 0 || fetches != wantFetches {
					t.Fatalf("after cancellation: state=%s payloads=%d fetches=%d", state, payloads, fetches)
				}
			})
		}
	}
}
