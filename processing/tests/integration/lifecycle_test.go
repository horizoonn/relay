//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertest"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
)

func deliveryFixture(
	t *testing.T,
) (*pgxpool.Pool, *postgres.Repository, domain.Run, domain.Attempt, domain.StoredResult) {
	t.Helper()
	pool, repo, _, run, execution := runningFixture(t)
	extract := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	var stored domain.StoredResult
	var jobID int64
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		createdAt := time.Now().UTC()
		if _, saveErr := tx.SaveResult(ctx, extract, uuid.New(), resultFixture(), createdAt); saveErr != nil {
			return fmt.Errorf(
				"save delivery fixture (run created %s, result created %s): %w",
				run.CreatedAt().Format(time.RFC3339Nano),
				createdAt.Format(time.RFC3339Nano),
				saveErr,
			)
		}
		var insertErr error
		jobID, insertErr = tx.InsertDelivery(ctx, run.ID())
		if insertErr != nil {
			return insertErr
		}
		if bindErr := tx.BindDeliveryJob(ctx, extract, jobID); bindErr != nil {
			return bindErr
		}
		var readErr error
		stored, readErr = tx.GetResult(ctx, run.ID())
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	delivery := claim(t, pool, "deliver", jobID)
	return pool, repo, run, reserve(t, repo, run.ID(), domain.PhaseDeliver, delivery, 0), stored
}

func reclaim(
	t *testing.T,
	pool *pgxpool.Pool,
	execution domain.Execution,
	queue string,
) domain.Execution {
	t.Helper()
	now := time.Now().UTC()
	_, err := riverpgxv5.New(pool).GetExecutor().JobRescueMany(t.Context(), &riverdriver.JobRescueManyParams{
		ID:           []int64{execution.JobID},
		Error:        [][]byte{[]byte(`{"error":"fixture rescue"}`)},
		FinalizedAt:  []*time.Time{nil},
		ScheduledAt:  []time.Time{now},
		Schema:       "processing",
		State:        []string{"available"},
		StuckHorizon: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return claim(t, pool, queue, execution.JobID)
}

func TestOperationBudgetRollbackReplayAndRestore(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	injected := errors.New("rollback dispatch charge")
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, startErr := tx.StartOperation(ctx, attempt); startErr != nil {
			return startErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	startedCount := 0
	for range 2 {
		if dispatchErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			started, startErr := tx.StartOperation(ctx, attempt)
			if started {
				startedCount++
			}
			return startErr
		}); dispatchErr != nil {
			t.Fatal(dispatchErr)
		}
	}
	if startedCount != 1 {
		t.Fatal("dispatch not idempotent")
	}
	restored := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 9)
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		started, startErr := tx.StartOperation(ctx, restored)
		if started {
			return errors.New("Content floor reset dispatch charge")
		}
		return startErr
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= domain.MaxFetchAttempts; i++ {
		execution = reclaim(t, pool, execution, "extract")
		attempt = reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
		if dispatchErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			started, startErr := tx.StartOperation(ctx, attempt)
			if startErr == nil && !started {
				return errors.New("new execution did not dispatch")
			}
			return startErr
		}); dispatchErr != nil {
			t.Fatal(dispatchErr)
		}
	}
	execution = reclaim(t, pool, execution, "extract")
	attempt = reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, startErr := tx.StartOperation(ctx, attempt)
		return startErr
	})
	if !errors.Is(err, domain.ErrFetchBudgetExhausted) {
		t.Fatal("fourth fetch permitted", err)
	}
	var fetch int
	var delivery int64
	if readErr := pool.QueryRow(
		t.Context(),
		`SELECT fetch_attempts,delivery_attempts FROM processing.runs WHERE run_id=$1`,
		run.ID(),
	).Scan(&fetch, &delivery); readErr != nil ||
		fetch != 3 ||
		delivery != 0 {
		t.Fatal("wrong dispatch counts", readErr)
	}
}

func TestConcurrentDispatchChargedOnce(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	firstTx := heldTransaction(t, pool)
	first, err := repo.WithTx(firstTx).StartOperation(t.Context(), attempt)
	if err != nil || !first {
		t.Fatal("first dispatch rejected", err)
	}
	var second bool
	done := blockedOperation(t, pool, firstTx, func(ctx context.Context, tx pgx.Tx) error {
		var startErr error
		second, startErr = repo.WithTx(tx).StartOperation(ctx, attempt)
		return startErr
	})
	if err := firstTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var fetches int
	if err := pool.QueryRow(
		t.Context(),
		`SELECT fetch_attempts FROM processing.runs WHERE run_id=$1`,
		run.ID(),
	).Scan(&fetches); err != nil {
		t.Fatal(err)
	}
	if second || fetches != 1 {
		t.Fatalf("repeated dispatch: started=%t fetches=%d", second, fetches)
	}
}

func TestDeliveryDispatchDoesNotExhaustFetch(t *testing.T) {
	pool, repo, run, attempt, stored := deliveryFixture(t)
	for i := 1; i <= 4; i++ {
		if dispatchErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			_, startErr := tx.StartOperation(ctx, attempt)
			return startErr
		}); dispatchErr != nil {
			t.Fatal(dispatchErr)
		}
		if i < 4 {
			next := reclaim(t, pool, attempt.Execution, "deliver")
			attempt = reserve(t, repo, run.ID(), domain.PhaseDeliver, next, 0)
		}
	}
	var fetch int
	var delivery int64
	if err := pool.QueryRow(
		t.Context(),
		`SELECT fetch_attempts,delivery_attempts FROM processing.runs WHERE run_id=$1`,
		run.ID(),
	).Scan(&fetch, &delivery); err != nil ||
		fetch != 0 ||
		delivery != 4 {
		t.Fatal("delivery spent extract budget", err)
	}
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		result, readErr := tx.GetResult(ctx, run.ID())
		if readErr == nil && result.Hash != stored.Hash {
			return errors.New("delivery changed payload")
		}
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionCleanupAndNativeJobAreAtomic(t *testing.T) {
	pool, repo, run, attempt, stored := deliveryFixture(t)
	driver := riverpgxv5.New(pool)
	client, err := river.NewClient(driver, &river.Config{Schema: "processing"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := rivertest.WorkContext(t.Context(), client)
	receipt := domain.Receipt{ID: stored.ID, Hash: stored.Hash, Outcome: stored.Result.Outcome}
	complete := func(ctx context.Context, tx *postgres.Tx) error {
		if completeErr := tx.CompleteAcknowledged(ctx, attempt, receipt, time.Now().UTC()); completeErr != nil {
			return completeErr
		}
		return tx.CompleteJob(ctx, run.ID(), domain.PhaseDeliver, attempt.Execution)
	}
	injected := errors.New("rollback after delivery completion")
	err = repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
		if completeErr := complete(ctx, tx); completeErr != nil {
			return completeErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	var state string
	var payloads int
	if readErr := pool.QueryRow(
		ctx,
		`SELECT state,(SELECT count(*) FROM processing.results WHERE run_id=$1) FROM processing.runs WHERE run_id=$1`,
		run.ID(),
	).Scan(&state, &payloads); readErr != nil ||
		state != "result_pending" ||
		payloads != 1 {
		t.Fatal("completion rollback lost payload", readErr)
	}
	if completeErr := repo.WithinTransaction(ctx, complete); completeErr != nil {
		t.Fatal(completeErr)
	}
	if _, deleteErr := pool.Exec(ctx, `DELETE FROM processing.river_job WHERE id=$1`, attempt.Execution.JobID); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	err = repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
		if replayErr := tx.CompleteReconciled(ctx, run.ID(), receipt, time.Now().UTC()); replayErr != nil {
			return replayErr
		}
		completedRun, readErr := tx.GetRun(ctx, run.ID())
		if readErr != nil {
			return readErr
		}
		if completedRun.State() != domain.RunCompleted ||
			completedRun.ResultID() != stored.ID ||
			completedRun.ResultHash() != stored.Hash {
			return errors.New("terminal receipt lost")
		}
		_, payloadErr := tx.GetResult(ctx, run.ID())
		if !errors.Is(payloadErr, pgx.ErrNoRows) {
			return errors.New("terminal payload retained")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	badReceipt := receipt
	badReceipt.Hash[0] ^= 1
	err = repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
		return tx.CompleteReconciled(ctx, run.ID(), badReceipt, time.Now().UTC())
	})
	if !errors.Is(err, domain.ErrResultConflict) {
		t.Fatal("conflicting terminal receipt accepted", err)
	}
}

func TestStaleDeliveryCannotCleanPayload(t *testing.T) {
	pool, repo, run, attempt, stored := deliveryFixture(t)
	receipt := domain.Receipt{ID: stored.ID, Hash: stored.Hash, Outcome: stored.Result.Outcome}
	next := reclaim(t, pool, attempt.Execution, "deliver")
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.CompleteAcknowledged(ctx, attempt, receipt, time.Now().UTC())
	})
	if !errors.Is(err, domain.ErrStaleExecution) {
		t.Fatal("old delivery execution completed", err)
	}
	_ = reserve(t, repo, run.ID(), domain.PhaseDeliver, next, 0)
	staleAttempt := attempt
	staleAttempt.Execution = next
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.CompleteAcknowledged(ctx, staleAttempt, receipt, time.Now().UTC())
	})
	if !errors.Is(err, domain.ErrStaleAttempt) {
		t.Fatal("old delivery attempt completed", err)
	}
	if readErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, payloadErr := tx.GetResult(ctx, run.ID())
		return payloadErr
	}); readErr != nil {
		t.Fatal("stale completion removed payload", readErr)
	}
}

func TestCancellationCleanupAndNativeRequestAreAtomic(t *testing.T) {
	pool, repo, run, attempt, stored := deliveryFixture(t)
	cancelRun := func(ctx context.Context, tx *postgres.Tx) error {
		if _, cancelErr := tx.CancelRun(ctx, run.ID(), time.Now().UTC()); cancelErr != nil {
			return cancelErr
		}
		return tx.CancelJob(ctx, run.ID(), domain.PhaseDeliver, attempt.Execution.JobID)
	}
	injected := errors.New("rollback native cancellation")
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if cancelErr := cancelRun(ctx, tx); cancelErr != nil {
			return cancelErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	var state string
	var payloads int
	var cancelRequested bool
	if readErr := pool.QueryRow(
		t.Context(),
		`SELECT state,(SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT metadata ? 'cancel_attempted_at' FROM processing.river_job WHERE id=$2) FROM processing.runs WHERE run_id=$1`,
		run.ID(),
		attempt.Execution.JobID,
	).Scan(&state, &payloads, &cancelRequested); readErr != nil ||
		state != "result_pending" ||
		payloads != 1 ||
		cancelRequested {
		t.Fatal("cancellation rollback changed run", readErr)
	}
	if cancelErr := repo.WithinTransaction(t.Context(), cancelRun); cancelErr != nil {
		t.Fatal(cancelErr)
	}
	if readErr := pool.QueryRow(
		t.Context(),
		`SELECT state,(SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT metadata ? 'cancel_attempted_at' FROM processing.river_job WHERE id=$2) FROM processing.runs WHERE run_id=$1`,
		run.ID(),
		attempt.Execution.JobID,
	).Scan(&state, &payloads, &cancelRequested); readErr != nil ||
		state != "cancelled" ||
		payloads != 0 ||
		!cancelRequested {
		t.Fatal("cancellation did not clean/fence", readErr)
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		receipt := domain.Receipt{ID: stored.ID, Hash: stored.Hash, Outcome: stored.Result.Outcome}
		return tx.CompleteAcknowledged(ctx, attempt, receipt, time.Now().UTC())
	})
	if !errors.Is(err, domain.ErrRunCancelled) {
		t.Fatal("late acknowledgement resurrected run", err)
	}
	if _, deleteErr := pool.Exec(
		t.Context(),
		`DELETE FROM processing.river_job WHERE id=$1`,
		attempt.Execution.JobID,
	); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	if replayErr := repo.WithinTransaction(t.Context(), cancelRun); replayErr != nil {
		t.Fatal("cancel replay requires queue history", replayErr)
	}
}

func TestDeletedRunsDrainBoundedBatches(t *testing.T) {
	pool, repo, _, base, execution := runningFixture(t)
	extract := reserve(t, repo, base.ID(), domain.PhaseExtract, execution, 0)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, extract, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	}); err != nil {
		t.Fatal(err)
	}
	for generation := int64(2); generation <= 3; generation++ {
		run, receipt := fixture(t)
		snapshot := run.Snapshot()
		snapshot.ItemID = base.ItemID()
		snapshot.Generation = generation
		run = restoreRunForTest(t, snapshot)
		receipt.ItemID = base.ItemID()
		receipt.ItemVersion = generation
		cleanupRun(t, pool, run)
		if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			return handoff(ctx, tx, run, receipt)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int{1, 1, 0} {
		err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			if i == 0 {
				if receiptErr := tx.RecordCancellation(ctx, base.ItemID(), 2, time.Now().UTC()); receiptErr != nil {
					return receiptErr
				}
			}
			runs, cancelErr := tx.CancelDeletedRuns(ctx, base.ItemID(), 1, time.Now().UTC())
			if cancelErr != nil {
				return cancelErr
			}
			if len(runs) != want {
				return errors.New("unexpected cancellation batch size")
			}
			for _, run := range runs {
				if run.ExtractJobID() != 0 {
					if nativeErr := tx.CancelJob(ctx, run.ID(), domain.PhaseExtract, run.ExtractJobID()); nativeErr != nil {
						return nativeErr
					}
				}
				if run.DeliveryJobID() != 0 {
					if nativeErr := tx.CancelJob(ctx, run.ID(), domain.PhaseDeliver, run.DeliveryJobID()); nativeErr != nil {
						return nativeErr
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var cancelled, pending, payloads int
	err := pool.QueryRow(
		t.Context(),
		`SELECT count(*) FILTER(WHERE state='cancelled'),count(*) FILTER(WHERE state='pending'),(SELECT count(*) FROM processing.results WHERE run_id=$2) FROM processing.runs WHERE item_id=$1`,
		base.ItemID(),
		base.ID(),
	).Scan(&cancelled, &pending, &payloads)
	if err != nil || cancelled != 2 || pending != 1 || payloads != 0 {
		t.Fatalf("deleted generations %d/%d/%d: %v", cancelled, pending, payloads, err)
	}
}

func TestDispatchCounterConstraints(t *testing.T) {
	pool, _, _, run, _ := runningFixture(t)
	for _, query := range []string{
		`UPDATE processing.runs SET fetch_attempts=4 WHERE run_id=$1`,
		`UPDATE processing.runs SET delivery_attempts=-1 WHERE run_id=$1`,
		`UPDATE processing.runs SET operation_started=true WHERE run_id=$1`,
	} {
		_, err := pool.Exec(t.Context(), query, run.ID())
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatal("invalid counter shape accepted", err)
		}
	}
}
