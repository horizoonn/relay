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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
)

func replacementNativeState(t *testing.T, pool *pgxpool.Pool, jobID int64, state string) {
	t.Helper()
	if state == "missing" {
		if _, err := pool.Exec(t.Context(), `DELETE FROM processing.river_job WHERE id=$1`, jobID); err != nil {
			t.Fatal(err)
		}
		return
	}
	now := time.Now().UTC()
	var finalized *time.Time
	if state == "completed" || state == "cancelled" || state == "discarded" {
		finalized = &now
	}
	_, err := riverpgxv5.New(pool).GetExecutor().JobRescueMany(t.Context(), &riverdriver.JobRescueManyParams{
		ID:           []int64{jobID},
		Error:        [][]byte{[]byte(`{"error":"fixture transition"}`)},
		FinalizedAt:  []*time.Time{finalized},
		ScheduledAt:  []time.Time{now},
		Schema:       "processing",
		State:        []string{state},
		StuckHorizon: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	var actual string
	if err := pool.QueryRow(
		t.Context(),
		`SELECT state FROM processing.river_job WHERE id=$1`,
		jobID,
	).Scan(&actual); err != nil ||
		actual != state {
		t.Fatal("native transition fixture failed", actual, err)
	}
}

func replaceJob(
	ctx context.Context,
	tx *postgres.Tx,
	runID uuid.UUID,
	phase domain.Phase,
	expectedID int64,
) (int64, error) {
	locked, err := tx.LockRun(ctx, runID)
	if err != nil {
		return 0, err
	}
	bind, err := tx.PrepareJobReplacement(ctx, locked, phase, expectedID)
	if err != nil {
		return 0, err
	}
	var id int64
	if phase == domain.PhaseExtract {
		id, err = tx.InsertExtract(ctx, runID)
	} else {
		id, err = tx.InsertDelivery(ctx, runID)
	}
	if err != nil {
		return 0, err
	}
	return id, bind(id, time.Now().UTC())
}

func replacementRun(t *testing.T, repo *postgres.Repository, runID uuid.UUID) domain.Run {
	t.Helper()
	var run domain.Run
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		var readErr error
		run, readErr = tx.GetRun(ctx, runID)
		return readErr
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestExtractReplacementPreservesBudgetsAndAttemptNumber(t *testing.T) {
	for _, nativeState := range []string{"missing", "completed", "cancelled", "discarded"} {
		t.Run(nativeState, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			old := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 9)
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, startErr := tx.StartOperation(ctx, old)
				return startErr
			}); err != nil {
				t.Fatal(err)
			}
			replacementNativeState(t, pool, execution.JobID, nativeState)
			var nextID int64
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				var replaceErr error
				nextID, replaceErr = replaceJob(ctx, tx, run.ID(), domain.PhaseExtract, execution.JobID)
				return replaceErr
			}); err != nil {
				t.Fatal(err)
			}
			current := replacementRun(t, repo, run.ID())
			if current.ExtractJobID() != nextID ||
				nextID == execution.JobID ||
				current.LastAttemptNumber() != 10 ||
				current.ActiveAttempt() != (domain.Attempt{}) ||
				current.OperationStarted() ||
				current.FetchAttempts() != 1 ||
				current.DeliveryAttempts() != 0 {
				t.Fatalf("replacement reset history: %+v", current)
			}
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, saveErr := tx.SaveResult(ctx, old, uuid.New(), resultFixture(), time.Now().UTC())
				return saveErr
			})
			if !errors.Is(err, domain.ErrStaleExecution) {
				t.Fatal("old execution wrote result", err)
			}
			next := reserve(t, repo, run.ID(), domain.PhaseExtract, claim(t, pool, "extract", nextID), 0)
			if next.Number != 11 || next.Token == old.Token {
				t.Fatal("replacement reused application attempt", next)
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, startErr := tx.StartOperation(ctx, next)
				return startErr
			}); err != nil {
				t.Fatal(err)
			}
			if current := replacementRun(t, repo, run.ID()); current.FetchAttempts() != 2 {
				t.Fatal("replacement reset dispatch budgets")
			}
		})
	}
}

func TestDeliveryReplacementPreservesImmutableResult(t *testing.T) {
	for _, nativeState := range []string{"missing", "completed", "cancelled", "discarded"} {
		t.Run(nativeState, func(t *testing.T) {
			pool, repo, run, old, stored := deliveryFixture(t)
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, startErr := tx.StartOperation(ctx, old)
				return startErr
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(
				t.Context(),
				`UPDATE processing.runs SET fetch_attempts=3 WHERE run_id=$1`,
				run.ID(),
			); err != nil {
				t.Fatal(err)
			}
			replacementNativeState(t, pool, old.Execution.JobID, nativeState)
			var nextID int64
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				var replaceErr error
				nextID, replaceErr = replaceJob(ctx, tx, run.ID(), domain.PhaseDeliver, old.Execution.JobID)
				if replaceErr != nil {
					return replaceErr
				}
				actual, readErr := tx.GetResult(ctx, run.ID())
				if readErr == nil && !reflect.DeepEqual(actual, stored) {
					return errors.New("replacement changed immutable result")
				}
				return readErr
			}); err != nil {
				t.Fatal(err)
			}
			current := replacementRun(t, repo, run.ID())
			if current.DeliveryJobID() != nextID ||
				nextID == old.Execution.JobID ||
				current.LastAttemptNumber() != old.Number ||
				current.ActiveAttempt() != (domain.Attempt{}) ||
				current.OperationStarted() ||
				current.FetchAttempts() != 3 ||
				current.DeliveryAttempts() != 1 ||
				current.ResultID() != stored.ID ||
				current.ResultHash() != stored.Hash ||
				current.State() != domain.RunResultPending {
				t.Fatal("replacement lost delivery state")
			}
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				receipt := domain.Receipt{ID: stored.ID, Hash: stored.Hash, Outcome: stored.Result.Outcome}
				return tx.CompleteAcknowledged(ctx, old, receipt, time.Now().UTC())
			})
			if !errors.Is(err, domain.ErrStaleExecution) {
				t.Fatal("old delivery completed repaired run", err)
			}
			next := reserve(t, repo, run.ID(), domain.PhaseDeliver, claim(t, pool, "deliver", nextID), 30)
			if next.Number != 31 {
				t.Fatal("Content floor lost after replacement")
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, startErr := tx.StartOperation(ctx, next)
				return startErr
			}); err != nil {
				t.Fatal(err)
			}
			if current := replacementRun(t, repo, run.ID()); current.FetchAttempts() != 3 ||
				current.DeliveryAttempts() != 2 {
				t.Fatal("delivery replacement reset budgets")
			}
		})
	}
}

func TestConcurrentJobReplacementCreatesOneCurrentJob(t *testing.T) {
	for _, phase := range []domain.Phase{domain.PhaseExtract, domain.PhaseDeliver} {
		t.Run(string(phase), func(t *testing.T) {
			var pool *pgxpool.Pool
			var repo *postgres.Repository
			var run domain.Run
			var oldID int64
			if phase == domain.PhaseExtract {
				var execution domain.Execution
				pool, repo, _, run, execution = runningFixture(t)
				oldID = execution.JobID
			} else {
				var attempt domain.Attempt
				pool, repo, run, attempt, _ = deliveryFixture(t)
				oldID = attempt.Execution.JobID
			}
			replacementNativeState(t, pool, oldID, "completed")
			first := heldTransaction(t, pool)
			currentID, err := replaceJob(t.Context(), repo.WithTx(first), run.ID(), phase, oldID)
			if err != nil {
				t.Fatal(err)
			}
			done := blockedOperation(t, pool, first, func(ctx context.Context, tx pgx.Tx) error {
				_, replaceErr := replaceJob(ctx, repo.WithTx(tx), run.ID(), phase, oldID)
				return replaceErr
			})
			if err := first.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, domain.ErrStaleExecution) {
				t.Fatal("stale replacement accepted", err)
			}
			current := replacementRun(t, repo, run.ID())
			actualID, kind := current.ExtractJobID(), "extract_web"
			if phase == domain.PhaseDeliver {
				actualID, kind = current.DeliveryJobID(), "deliver_result"
			}
			var jobs int
			if err := pool.QueryRow(
				t.Context(),
				`SELECT count(*) FROM processing.river_job WHERE kind=$1 AND args->>'run_id'=$2`,
				kind,
				run.ID().String(),
			).Scan(&jobs); err != nil ||
				jobs != 2 ||
				actualID != currentID {
				t.Fatal("race created extra native job", jobs, err)
			}
		})
	}
}

func TestJobReplacementRollbackRestoresReferenceAndFence(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	old := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 4)
	replacementNativeState(t, pool, execution.JobID, "completed")
	before := replacementRun(t, repo, run.ID())
	injected := errors.New("rollback replacement")
	for _, afterBind := range []bool{false, true} {
		err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			locked, lockErr := tx.LockRun(ctx, run.ID())
			if lockErr != nil {
				return lockErr
			}
			bind, lockErr := tx.PrepareJobReplacement(ctx, locked, domain.PhaseExtract, execution.JobID)
			if lockErr != nil {
				return lockErr
			}
			newID, insertErr := tx.InsertExtract(ctx, run.ID())
			if insertErr != nil {
				return insertErr
			}
			if newID == old.Execution.JobID {
				return errors.New("completed job prevented repair insertion")
			}
			if afterBind {
				if bindErr := bind(newID, time.Now().UTC()); bindErr != nil {
					return bindErr
				}
			}
			return injected
		})
		if !errors.Is(err, injected) {
			t.Fatal(err)
		}
		if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
			t.Fatal("rollback changed fence or history")
		}
		_, _, jobs := counts(t, pool, run)
		if jobs != 1 {
			t.Fatal("rollback left an orphan replacement", jobs)
		}
	}
}

func TestJobReplacementRejectsRunnableNativeStates(t *testing.T) {
	for _, state := range []string{
		"running",
		"available",
		"pending",
		"retryable",
		"scheduled",
		"cancellation_requested",
	} {
		t.Run(state, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			if state == "cancellation_requested" {
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					return tx.CancelJob(ctx, run.ID(), domain.PhaseExtract, execution.JobID)
				}); err != nil {
					t.Fatal(err)
				}
			} else if state != "running" {
				replacementNativeState(t, pool, execution.JobID, state)
			}
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, replaceErr := replaceJob(ctx, tx, run.ID(), domain.PhaseExtract, execution.JobID)
				return replaceErr
			})
			if !errors.Is(err, domain.ErrJobRunnable) {
				t.Fatal("runnable job replaced", err)
			}
			_, _, jobs := counts(t, pool, run)
			if jobs != 1 {
				t.Fatal("rejected replacement inserted job")
			}
		})
	}
}

func TestJobReplacementRejectsDeletedAndExhaustedRuns(t *testing.T) {
	for _, reason := range []string{"deleted", "budget"} {
		t.Run(reason, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			_ = reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
			if reason == "deleted" {
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					return tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), time.Now().UTC())
				}); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "budget" {
				if _, err := pool.Exec(
					t.Context(),
					`UPDATE processing.runs SET fetch_attempts=3 WHERE run_id=$1`,
					run.ID(),
				); err != nil {
					t.Fatal(err)
				}
			}
			replacementNativeState(t, pool, execution.JobID, "discarded")
			before := replacementRun(t, repo, run.ID())
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, replaceErr := replaceJob(ctx, tx, run.ID(), domain.PhaseExtract, execution.JobID)
				return replaceErr
			})
			want := domain.ErrRunCancelled
			if reason == "budget" {
				want = domain.ErrFetchBudgetExhausted
			}
			if !errors.Is(err, want) {
				t.Fatal("forbidden replacement accepted", err)
			}
			if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
				t.Fatal("rejected replacement mutated run")
			}
		})
	}
}

func TestDeliveryReplacementRejectsCorruptPayload(t *testing.T) {
	pool, repo, run, attempt, _ := deliveryFixture(t)
	replacementNativeState(t, pool, attempt.Execution.JobID, "discarded")
	if _, err := pool.Exec(t.Context(), `UPDATE processing.results SET payload='\x01' WHERE run_id=$1`, run.ID()); err != nil {
		t.Fatal(err)
	}
	before := replacementRun(t, repo, run.ID())
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, replaceErr := replaceJob(ctx, tx, run.ID(), domain.PhaseDeliver, attempt.Execution.JobID)
		return replaceErr
	})
	if !errors.Is(err, domain.ErrCorruptResult) {
		t.Fatal("corrupt payload requeued", err)
	}
	if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
		t.Fatal("corrupt result was replaced")
	}
}

func TestReplacementAttemptShapeConstraints(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	old := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 9)
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE processing.runs SET attempt_token=NULL,attempt_phase=NULL,execution_job_id=NULL,execution_attempt=NULL,execution_attempted_at=NULL WHERE run_id=$1`,
		run.ID(),
	); err != nil {
		t.Fatal(err)
	}
	if actual := replacementRun(t, repo, run.ID()); actual.LastAttemptNumber() != old.Number ||
		actual.ActiveAttempt() != (domain.Attempt{}) {
		t.Fatal("cleared fence lost high-water number")
	}
	for _, mutation := range []string{
		"attempt_no=-1",
		"operation_started=true",
		"attempt_token='00000000-0000-0000-0000-000000000001'",
	} {
		_, err := pool.Exec(t.Context(), `UPDATE processing.runs SET `+mutation+` WHERE run_id=$1`, run.ID())
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatal("invalid cleared-fence shape accepted", mutation, err)
		}
	}
}

func TestReplacementSerializesWithDeletion(t *testing.T) {
	for _, deletionFirst := range []bool{false, true} {
		name := "replacement-first"
		if deletionFirst {
			name = "deletion-first"
		}
		t.Run(name, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			replacementNativeState(t, pool, execution.JobID, "completed")
			replace := func(ctx context.Context, tx pgx.Tx) error {
				_, err := replaceJob(ctx, repo.WithTx(tx), run.ID(), domain.PhaseExtract, execution.JobID)
				return err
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
					if err := wrapped.CancelJob(ctx, target.ID(), domain.PhaseExtract, target.ExtractJobID()); err != nil {
						return err
					}
				}
				return nil
			}
			firstCall, secondCall := replace, remove
			if deletionFirst {
				firstCall, secondCall = remove, replace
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
				t.Fatal("deletion lost replacement race", err)
			}
			if !deletionFirst && err != nil {
				t.Fatal(err)
			}
			current := replacementRun(t, repo, run.ID())
			if current.State() != domain.RunCancelled {
				t.Fatal("replacement revived deleted target")
			}
			_, _, jobs := counts(t, pool, run)
			wantJobs := 2
			if deletionFirst {
				wantJobs = 1
			}
			if jobs != wantJobs {
				t.Fatal("deletion race left orphan jobs", jobs)
			}
			var state string
			if err := pool.QueryRow(
				t.Context(),
				`SELECT state FROM processing.river_job WHERE id=$1`,
				current.ExtractJobID(),
			).Scan(&state); err != nil ||
				(state != "completed" &&
					state != "cancelled") {
				t.Fatal("deletion left current job runnable", state, err)
			}
		})
	}
}

func TestReplacementRecoversAbsentReference(t *testing.T) {
	for _, phase := range []domain.Phase{domain.PhaseExtract, domain.PhaseDeliver} {
		t.Run(string(phase), func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			if phase == domain.PhaseDeliver {
				extract := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					_, saveErr := tx.SaveResult(ctx, extract, uuid.New(), resultFixture(), time.Now().UTC())
					return saveErr
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				replacementNativeState(t, pool, execution.JobID, "missing")
				if _, err := pool.Exec(
					t.Context(),
					`UPDATE processing.runs SET extract_job_id=NULL WHERE run_id=$1`,
					run.ID(),
				); err != nil {
					t.Fatal(err)
				}
			}
			var nextID int64
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				var replaceErr error
				nextID, replaceErr = replaceJob(ctx, tx, run.ID(), phase, 0)
				return replaceErr
			}); err != nil {
				t.Fatal(err)
			}
			current := replacementRun(t, repo, run.ID())
			id := current.ExtractJobID()
			if phase == domain.PhaseDeliver {
				id = current.DeliveryJobID()
			}
			if id != nextID || id == 0 || current.ActiveAttempt() != (domain.Attempt{}) {
				t.Fatal("missing reference not repaired")
			}
		})
	}
}

func TestReplacementRejectsForeignOrMissingCandidate(t *testing.T) {
	for _, candidate := range []string{"foreign-run", "wrong-phase", "missing", "old-reference"} {
		t.Run(candidate, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			replacementNativeState(t, pool, execution.JobID, "completed")
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				locked, lockErr := tx.LockRun(ctx, run.ID())
				if lockErr != nil {
					return lockErr
				}
				bind, lockErr := tx.PrepareJobReplacement(ctx, locked, domain.PhaseExtract, execution.JobID)
				if lockErr != nil {
					return lockErr
				}
				id := int64(9223372036854775807)
				var insertErr error
				switch candidate {
				case "foreign-run":
					id, insertErr = tx.InsertExtract(ctx, uuid.New())
				case "wrong-phase":
					id, insertErr = tx.InsertDelivery(ctx, run.ID())
				case "old-reference":
					id = execution.JobID
				}
				if insertErr != nil {
					return insertErr
				}
				return bind(id, time.Now().UTC())
			})
			want := domain.ErrStaleExecution
			if candidate == "old-reference" {
				want = domain.ErrInvalidAttempt
			}
			if candidate == "missing" {
				want = pgx.ErrNoRows
			}
			if !errors.Is(err, want) {
				t.Fatal("invalid native binding accepted", err)
			}
			if current := replacementRun(t, repo, run.ID()); current.ExtractJobID() != execution.JobID {
				t.Fatal("invalid candidate changed reference")
			}
		})
	}
}

func TestQuarantineBlocksReplacementUntilResume(t *testing.T) {
	pool, repo, run, attempt, stored := deliveryFixture(t)
	ctx := t.Context()
	for n := 1; n <= domain.MaxResultRejections; n++ {
		if n > 1 {
			execution := reclaim(t, pool, attempt.Execution, "deliver")
			attempt = reserve(t, repo, run.ID(), domain.PhaseDeliver, execution, 0)
		}
		if err := repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
			started, err := tx.StartOperation(ctx, attempt)
			if err != nil {
				return err
			}
			if !started {
				return errors.New("delivery did not start")
			}
			count, err := tx.RecordResultRejection(ctx, attempt)
			if err == nil && count != n {
				return errors.New("unexpected rejection count")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	replacementNativeState(t, pool, attempt.Execution.JobID, "discarded")
	repair := func() error {
		return repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
			locked, err := tx.LockRun(ctx, run.ID())
			if err != nil {
				return err
			}
			changed, err := tx.RepairJob(ctx, locked, time.Now().UTC())
			if err == nil && !changed {
				return errors.New("expected a replacement")
			}
			return err
		})
	}
	if err := repair(); !errors.Is(err, domain.ErrResultQuarantined) {
		t.Fatalf("quarantine: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE processing.results SET payload_hash=set_byte(payload_hash,0,get_byte(payload_hash,0) # 1) WHERE run_id=$1`, run.ID()); err != nil {
		t.Fatal(err)
	}
	if err := repair(); !errors.Is(err, domain.ErrCorruptResult) {
		t.Fatalf("masked corrupt receipt: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE processing.results SET payload_hash=$2, rejection_count=0, quarantined_at=NULL WHERE run_id=$1`, run.ID(), stored.Hash[:]); err != nil {
		t.Fatal(err)
	}
	if err := repair(); err != nil {
		t.Fatal(err)
	}
	if current := replacementRun(t, repo, run.ID()); current.DeliveryJobID() == attempt.Execution.JobID || current.ResultID() != stored.ID {
		t.Fatal("resume must replace only the job")
	}
}
