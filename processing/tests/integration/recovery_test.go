//go:build integration

package integration

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertest"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
)

func exhaustedFixture(
	t *testing.T,
	state string,
) (*pgxpool.Pool, *postgres.Repository, domain.Run, domain.Attempt) {
	t.Helper()
	pool, repo, _, run, execution := runningFixture(t)
	var attempt domain.Attempt
	for i := range domain.MaxFetchAttempts {
		if i != 0 {
			execution = reclaim(t, pool, execution, "extract")
		}
		attempt = reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
		if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			_, startErr := tx.StartOperation(ctx, attempt)
			return startErr
		}); err != nil {
			t.Fatal(err)
		}
	}
	if state != "running" {
		replacementNativeState(t, pool, execution.JobID, state)
	}
	return pool, repo, run, attempt
}

func recoverExhausted(
	ctx context.Context,
	tx *postgres.Tx,
	runID uuid.UUID,
	expectedJobID int64,
	resultID uuid.UUID,
	now time.Time,
) error {
	locked, err := tx.LockRun(ctx, runID)
	if err != nil {
		return err
	}
	bind, err := tx.PrepareExhaustedFetch(ctx, locked, expectedJobID, resultID, now)
	if err != nil || bind == nil {
		return err
	}
	jobID, err := tx.InsertDelivery(ctx, runID)
	if err != nil {
		return err
	}
	return bind(jobID, now)
}

func TestExhaustedFetchRecoveryAndDelivery(t *testing.T) {
	for _, state := range []string{"missing", "completed", "cancelled", "discarded"} {
		t.Run(state, func(t *testing.T) {
			pool, repo, run, old := exhaustedFixture(t, state)
			resultID := uuid.New()
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				return recoverExhausted(ctx, tx, run.ID(), old.Execution.JobID, resultID, run.CreatedAt().Add(-time.Second))
			}); err != nil {
				t.Fatal(err)
			}
			current := replacementRun(t, repo, run.ID())
			if current.State() != domain.RunResultPending ||
				current.FetchAttempts() != 3 ||
				current.LastAttemptNumber() != old.Number ||
				current.ActiveAttempt() != (domain.Attempt{}) ||
				current.OperationStarted() ||
				current.DeliveryJobID() == 0 {
				t.Fatal("recovery lost fence/budget")
			}
			var stored domain.StoredResult
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				var readErr error
				stored, readErr = tx.GetResult(ctx, run.ID())
				return readErr
			}); err != nil {
				t.Fatal(err)
			}
			if stored.ID != resultID ||
				!stored.CreatedAt.Equal(run.CreatedAt()) ||
				!reflect.DeepEqual(stored.Result, domain.RecoveryFailureResult()) {
				t.Fatal("recovery invented extraction content")
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				return recoverExhausted(ctx, tx, run.ID(), old.Execution.JobID, resultID, run.CreatedAt())
			}); err != nil {
				t.Fatal("receipt replay failed", err)
			}
			if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, current) {
				t.Fatal("replay mutated recovery state")
			}
			next := reserve(t, repo, run.ID(), domain.PhaseDeliver, claim(t, pool, "deliver", current.DeliveryJobID()), 10)
			if next.Number != 11 {
				t.Fatal("recovery ignored Content floor")
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, startErr := tx.StartOperation(ctx, next)
				return startErr
			}); err != nil {
				t.Fatal(err)
			}
			driver := riverpgxv5.New(pool)
			client, clientErr := river.NewClient(driver, &river.Config{Schema: "processing"})
			if clientErr != nil {
				t.Fatal(clientErr)
			}
			nativeCtx := rivertest.WorkContext(t.Context(), client)
			if err := repo.WithinTransaction(nativeCtx, func(ctx context.Context, tx *postgres.Tx) error {
				receipt := domain.Receipt{ID: stored.ID, Hash: stored.Hash, Outcome: stored.Result.Outcome}
				if completeErr := tx.CompleteAcknowledged(ctx, next, receipt, run.CreatedAt().Add(-time.Second)); completeErr != nil {
					return completeErr
				}
				return tx.CompleteJob(ctx, run.ID(), domain.PhaseDeliver, next.Execution)
			}); err != nil {
				t.Fatal("failed result could not complete", err)
			}
			if _, err := pool.Exec(
				t.Context(),
				`DELETE FROM processing.river_job WHERE args->>'run_id'=$1`,
				run.ID().String(),
			); err != nil {
				t.Fatal(err)
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				return recoverExhausted(ctx, tx, run.ID(), old.Execution.JobID, resultID, run.CreatedAt())
			}); err != nil {
				t.Fatal("terminal replay recreated delivery", err)
			}
			if actual := replacementRun(t, repo, run.ID()); actual.State() != domain.RunCompleted ||
				!actual.CompletedAt().Equal(run.CreatedAt()) ||
				actual.FetchAttempts() != 3 ||
				actual.DeliveryAttempts() != 1 {
				t.Fatal("terminal recovery receipt lost")
			}
		})
	}
}

func TestRecoveryHandoffRollbackAtEveryBoundary(t *testing.T) {
	pool, repo, run, old := exhaustedFixture(t, "discarded")
	before := replacementRun(t, repo, run.ID())
	injected := errors.New("rollback recovery")
	for _, stop := range []string{"result", "insert", "bind"} {
		t.Run(stop, func(t *testing.T) {
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				resultID := uuid.New()
				locked, lockErr := tx.LockRun(ctx, run.ID())
				if lockErr != nil {
					return lockErr
				}
				bind, saveErr := tx.PrepareExhaustedFetch(ctx, locked, old.Execution.JobID, resultID, time.Now().UTC())
				if saveErr != nil {
					return saveErr
				}
				if stop == "result" {
					return injected
				}
				jobID, insertErr := tx.InsertDelivery(ctx, run.ID())
				if insertErr != nil {
					return insertErr
				}
				if stop == "insert" {
					return injected
				}
				if bindErr := bind(jobID, time.Now().UTC()); bindErr != nil {
					return bindErr
				}
				return injected
			})
			if !errors.Is(err, injected) {
				t.Fatal(err)
			}
			if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
				t.Fatal("rollback changed old run/fence")
			}
			var results, deliveries int
			if err := pool.QueryRow(
				t.Context(),
				`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE kind='deliver_result' AND args->>'run_id'=$2)`,
				run.ID(),
				run.ID().String(),
			).Scan(&results, &deliveries); err != nil ||
				results != 0 ||
				deliveries != 0 {
				t.Fatal("rollback left payload/job", err)
			}
		})
	}
}

func TestConcurrentRecoveryCreatesOneFailedResultAndDelivery(t *testing.T) {
	pool, repo, run, old := exhaustedFixture(t, "completed")
	resultID := uuid.New()
	first := heldTransaction(t, pool)
	if err := recoverExhausted(t.Context(), repo.WithTx(first), run.ID(), old.Execution.JobID, resultID, run.CreatedAt()); err != nil {
		t.Fatal(err)
	}
	done := blockedOperation(t, pool, first, func(ctx context.Context, tx pgx.Tx) error {
		return recoverExhausted(ctx, repo.WithTx(tx), run.ID(), old.Execution.JobID, resultID, run.CreatedAt())
	})
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var results, deliveries int
	if err := pool.QueryRow(
		t.Context(),
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE kind='deliver_result' AND args->>'run_id'=$2)`,
		run.ID(),
		run.ID().String(),
	).Scan(&results, &deliveries); err != nil ||
		results != 1 ||
		deliveries != 1 {
		t.Fatal("concurrent recovery duplicated handoff", err)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return recoverExhausted(ctx, tx, run.ID(), old.Execution.JobID, uuid.New(), run.CreatedAt())
	})
	if !errors.Is(err, domain.ErrResultConflict) {
		t.Fatal("different receipt replaced recovery result", err)
	}
}

func TestRecoveryRejectsRunningDeletedAndUsefulResults(t *testing.T) {
	for _, reason := range []string{"running", "deleted", "not-exhausted", "ready", "corrupt"} {
		t.Run(reason, func(t *testing.T) {
			pool, repo, run, old := exhaustedFixture(t, "running")
			if reason == "ready" || reason == "corrupt" {
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					_, saveErr := tx.SaveResult(ctx, old, uuid.New(), resultFixture(), time.Now().UTC())
					return saveErr
				}); err != nil {
					t.Fatal(err)
				}
				if reason == "corrupt" {
					if _, err := pool.Exec(
						t.Context(),
						`UPDATE processing.results SET payload='\x01' WHERE run_id=$1`,
						run.ID(),
					); err != nil {
						t.Fatal(err)
					}
				}
			}
			if reason == "deleted" {
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					return tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), time.Now().UTC())
				}); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "not-exhausted" {
				if _, err := pool.Exec(
					t.Context(),
					`UPDATE processing.runs SET fetch_attempts=2 WHERE run_id=$1`,
					run.ID(),
				); err != nil {
					t.Fatal(err)
				}
			}
			if reason != "running" {
				replacementNativeState(t, pool, old.Execution.JobID, "discarded")
			}
			before := replacementRun(t, repo, run.ID())
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				return recoverExhausted(ctx, tx, run.ID(), old.Execution.JobID, uuid.New(), run.CreatedAt())
			})
			want := domain.ErrJobRunnable
			switch reason {
			case "deleted":
				want = domain.ErrRunCancelled
			case "not-exhausted":
				want = domain.ErrStaleAttempt
			case "ready", "corrupt":
				want = domain.ErrResultConflict
			}
			if !errors.Is(err, want) {
				t.Fatal("ineligible recovery accepted", err)
			}
			if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
				t.Fatal("recovery overwrote original state")
			}
		})
	}
}

func TestRecoverySerializesWithDeletion(t *testing.T) {
	for _, deletionFirst := range []bool{false, true} {
		name := "recovery-first"
		if deletionFirst {
			name = "deletion-first"
		}
		t.Run(name, func(t *testing.T) {
			pool, repo, run, old := exhaustedFixture(t, "missing")
			resultID := uuid.New()
			performRecovery := func(ctx context.Context, tx pgx.Tx) error {
				return recoverExhausted(ctx, repo.WithTx(tx), run.ID(), old.Execution.JobID, resultID, run.CreatedAt())
			}
			remove := func(ctx context.Context, tx pgx.Tx) error {
				now := time.Now().UTC()
				wrapped := repo.WithTx(tx)
				if err := wrapped.RecordCancellation(ctx, run.ItemID(), run.Generation(), now); err != nil {
					return err
				}
				cancelled, err := wrapped.CancelDeletedRuns(ctx, run.ItemID(), 1, now)
				if err != nil {
					return err
				}
				for _, target := range cancelled {
					if target.DeliveryJobID() != 0 {
						if cancelErr := wrapped.CancelJob(ctx, target.ID(), domain.PhaseDeliver, target.DeliveryJobID()); cancelErr != nil {
							return cancelErr
						}
					}
				}
				return nil
			}
			firstCall, secondCall := performRecovery, remove
			if deletionFirst {
				firstCall, secondCall = remove, performRecovery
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
			if deletionFirst && !errors.Is(err, domain.ErrRunCancelled) {
				t.Fatal("deleted run recovered", err)
			}
			if !deletionFirst && err != nil {
				t.Fatal(err)
			}
			if current := replacementRun(t, repo, run.ID()); current.State() != domain.RunCancelled {
				t.Fatal("recovery revived cancelled run")
			}
			var payloads int
			if err := pool.QueryRow(
				t.Context(),
				`SELECT count(*) FROM processing.results WHERE run_id=$1`,
				run.ID(),
			).Scan(&payloads); err != nil ||
				payloads != 0 {
				t.Fatal("deletion left recovery payload", err)
			}
		})
	}
}

func TestRecoveryDeliveryBindingRejectsInvalidCandidateAndReceipt(t *testing.T) {
	for _, reason := range []string{"foreign", "extract", "hash", "cancelled", "deleted"} {
		t.Run(reason, func(t *testing.T) {
			pool, repo, run, old := exhaustedFixture(t, "missing")
			err := pgx.BeginFunc(t.Context(), pool, func(raw pgx.Tx) error {
				ctx := t.Context()
				tx := repo.WithTx(raw)
				resultID := uuid.New()
				locked, lockErr := tx.LockRun(ctx, run.ID())
				if lockErr != nil {
					return lockErr
				}
				bind, saveErr := tx.PrepareExhaustedFetch(ctx, locked, old.Execution.JobID, resultID, time.Now().UTC())
				if saveErr != nil {
					return saveErr
				}
				var jobID int64
				var insertErr error
				switch reason {
				case "foreign":
					jobID, insertErr = tx.InsertDelivery(ctx, uuid.New())
				case "extract":
					jobID, insertErr = tx.InsertExtract(ctx, run.ID())
				default:
					jobID, insertErr = tx.InsertDelivery(ctx, run.ID())
				}
				if insertErr != nil {
					return insertErr
				}
				if reason == "hash" {
					if _, err := raw.Exec(ctx, `UPDATE processing.results SET payload_hash=set_byte(payload_hash,0,get_byte(payload_hash,0) # 1) WHERE run_id=$1`, run.ID()); err != nil {
						return err
					}
				}
				if reason == "cancelled" {
					if cancelErr := tx.CancelJob(ctx, run.ID(), domain.PhaseDeliver, jobID); cancelErr != nil {
						return cancelErr
					}
				}
				if reason == "deleted" {
					if markerErr := tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), time.Now().UTC()); markerErr != nil {
						return markerErr
					}
				}
				return bind(jobID, time.Now().UTC())
			})
			want := domain.ErrStaleExecution
			if reason == "hash" {
				want = domain.ErrResultConflict
			}
			if reason == "deleted" {
				want = domain.ErrRunCancelled
			}
			if !errors.Is(err, want) {
				t.Fatal("unsafe delivery binding accepted", err)
			}
			if current := replacementRun(t, repo, run.ID()); current.State() != domain.RunPending ||
				current.DeliveryJobID() != 0 {
				t.Fatal("invalid binding committed recovery")
			}
		})
	}
}
