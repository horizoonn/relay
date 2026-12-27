//go:build integration

package integration

import (
	"context"
	"errors"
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
	"github.com/riverqueue/river/rivertype"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

func runningFixture(
	t *testing.T,
) (*pgxpool.Pool, *postgres.Repository, *riverqueue.Queue, domain.Run, domain.Execution) {
	t.Helper()
	pool := testPool(t)
	repo, queue := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return handoff(ctx, tx, run, receipt)
	}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(
		t.Context(),
		`SELECT extract_job_id FROM processing.runs WHERE run_id=$1`,
		run.ID(),
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return pool, repo, queue, run, claim(t, pool, "extract", id)
}

func claim(t *testing.T, pool *pgxpool.Pool, queue string, jobID int64) domain.Execution {
	t.Helper()
	claimCtx, cancelClaim := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelClaim()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	var jobs *riverdriver.JobGetAvailableResult
	for {
		var claimErr error
		jobs, claimErr = riverpgxv5.New(pool).GetExecutor().JobGetAvailable(claimCtx, &riverdriver.JobGetAvailableParams{
			ClientID:       "processing-fixture",
			MaxAttemptedBy: 10,
			MaxToLock:      1,
			Queue:          queue,
			Schema:         "processing",
		})
		if claimErr != nil {
			t.Fatal(claimErr)
		}
		if len(jobs.Jobs) > 0 {
			break
		}
		select {
		case <-claimCtx.Done():
		case <-ticker.C:
			continue
		}
		break
	}

	if len(jobs.Jobs) != 1 || jobs.Jobs[0].ID != jobID || jobs.Jobs[0].AttemptedAt == nil {
		var state string
		var scheduled, databaseNow time.Time
		readErr := pool.QueryRow(
			t.Context(),
			`SELECT state::text,scheduled_at,clock_timestamp() FROM processing.river_job WHERE id=$1`,
			jobID,
		).Scan(&state, &scheduled, &databaseNow)
		var ids []int64
		for _, job := range jobs.Jobs {
			ids = append(ids, job.ID)
		}
		t.Fatalf(
			"unexpected native claim: wanted=%d got=%v state=%s scheduled=%s database_now=%s host_now=%s read_error=%v",
			jobID,
			ids,
			state,
			scheduled.Format(time.RFC3339Nano),
			databaseNow.Format(time.RFC3339Nano),
			time.Now().UTC().Format(time.RFC3339Nano),
			readErr,
		)
	}
	job := jobs.Jobs[0]
	return domain.Execution{
		JobID:       job.ID,
		Attempt:     job.Attempt,
		AttemptedAt: *job.AttemptedAt,
	}
}

func reserve(
	t *testing.T,
	repo *postgres.Repository,
	runID uuid.UUID,
	phase domain.Phase,
	execution domain.Execution,
	floor int64,
) domain.Attempt {
	t.Helper()
	var attempt domain.Attempt
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		var reservationErr error
		_, attempt, reservationErr = tx.ReserveAttempt(ctx, runID, phase, execution, floor)
		return reservationErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}

func resultFixture() domain.Result {
	return domain.Result{
		Outcome:   domain.OutcomeReady,
		Metadata:  domain.Metadata{Title: "Статья"},
		PlainText: "Текст для поиска",
		Coverage: domain.Coverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		ExtractorVersion: "fixture-v1",
	}
}

func TestAttemptReservationReplayRestoreAndTakeover(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	first := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	replay := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	if !first.Equal(replay) || first.Number != 1 {
		t.Fatal("reservation replay changed attempt")
	}
	recovered := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 9)
	if recovered.Number != 10 || recovered.Token == first.Token {
		t.Fatal("Content floor not respected")
	}
	driver := riverpgxv5.New(pool).GetExecutor()
	now := time.Now().UTC()
	_, err := driver.JobRescueMany(t.Context(), &riverdriver.JobRescueManyParams{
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
	next := claim(t, pool, "extract", execution.JobID)
	if next.Equal(execution) {
		t.Fatal("native reclaim retained execution identity")
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, recovered, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleExecution) {
		t.Fatal("old execution persisted before new reservation", err)
	}
	current := reserve(t, repo, run.ID(), domain.PhaseExtract, next, 0)
	if current.Number != 11 || current.Token == recovered.Token {
		t.Fatal("takeover did not advance application attempt")
	}
	wrong := current
	wrong.Execution.AttemptedAt = wrong.Execution.AttemptedAt.Add(-time.Microsecond)
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, wrong, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleExecution) {
		t.Fatal("timestamp mismatch accepted", err)
	}
	wrong = current
	wrong.Token = uuid.New()
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, wrong, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleAttempt) {
		t.Fatal("wrong application token accepted", err)
	}
}

func TestResultDeliveryHandoffRollbackAndImmutableReplay(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	resultID := uuid.New()
	result := resultFixture()
	createdAt := run.CreatedAt().Add(-time.Second)
	injected := errors.New("injected after delivery enqueue")
	var deliveryID int64
	persist := func(ctx context.Context, tx *postgres.Tx) error {
		if _, err := tx.SaveResult(ctx, attempt, resultID, result, createdAt); err != nil {
			return err
		}
		var insertErr error
		deliveryID, insertErr = tx.InsertDelivery(ctx, run.ID())
		if insertErr != nil {
			return insertErr
		}
		return tx.BindDeliveryJob(ctx, attempt, deliveryID)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if handoffErr := persist(ctx, tx); handoffErr != nil {
			return handoffErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	var payloads, deliveries int
	var state string
	err = pool.QueryRow(
		t.Context(),
		`SELECT state,(SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE kind='deliver_result' AND args->>'run_id'=$2) FROM processing.runs WHERE run_id=$1`,
		run.ID(),
		run.ID().String(),
	).Scan(&state, &payloads, &deliveries)
	if err != nil || state != "pending" || payloads != 0 || deliveries != 0 {
		t.Fatalf("rollback %s/%d/%d: %v", state, payloads, deliveries, err)
	}
	if persistErr := repo.WithinTransaction(t.Context(), persist); persistErr != nil {
		t.Fatal(persistErr)
	}
	var storedAt time.Time
	if readErr := pool.QueryRow(t.Context(), `SELECT created_at FROM processing.results WHERE run_id=$1`, run.ID()).Scan(&storedAt); readErr != nil ||
		!storedAt.Equal(run.CreatedAt()) {
		t.Fatalf("result time = %v, run created at %v, error = %v", storedAt, run.CreatedAt(), readErr)
	}
	if replayErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		changed, saveErr := tx.SaveResult(ctx, attempt, resultID, result, run.CreatedAt().Add(-time.Second))
		if saveErr != nil {
			return saveErr
		}
		if changed {
			return errors.New("replay changed result")
		}
		return nil
	}); replayErr != nil {
		t.Fatal(replayErr)
	}
	for _, conflict := range []struct {
		id     uuid.UUID
		result domain.Result
	}{{
		id:     uuid.New(),
		result: result,
	}, {
		id:     resultID,
		result: func() domain.Result { x := result; x.PlainText += " другой"; return x }(),
	}} {
		err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			_, saveErr := tx.SaveResult(ctx, attempt, conflict.id, conflict.result, time.Now().UTC())
			return saveErr
		})
		if !errors.Is(err, domain.ErrResultConflict) {
			t.Fatal("changed result accepted", err)
		}
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		stored, readErr := tx.GetResult(ctx, run.ID())
		if readErr != nil {
			return readErr
		}
		if stored.ID != resultID || stored.Result.PlainText != result.PlainText {
			return errors.New("immutable result changed")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deliveryExecution := claim(t, pool, "deliver", deliveryID)
	deliveryAttempt := reserve(t, repo, run.ID(), domain.PhaseDeliver, deliveryExecution, 0)
	if deliveryAttempt.Number != 2 || deliveryAttempt.Token == attempt.Token {
		t.Fatal("delivery reuses extract attempt")
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, attempt, resultID, result, time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleAttempt) {
		t.Fatal("old extract token accepted after delivery reservation", err)
	}
}

func TestCancellationFencesRunningAttempt(t *testing.T) {
	_, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, attempt, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrRunCancelled) {
		t.Fatal("deleted target accepted result", err)
	}
}

func TestCorruptPayloadAndAttemptConstraints(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, attempt, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, corruptErr := pool.Exec(
		t.Context(),
		`UPDATE processing.results SET payload=decode('ff','hex') WHERE run_id=$1`,
		run.ID(),
	); corruptErr != nil {
		t.Fatal(corruptErr)
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, readErr := tx.GetResult(ctx, run.ID())
		return readErr
	})
	if !errors.Is(err, domain.ErrCorruptResult) {
		t.Fatal("corrupt payload accepted", err)
	}
	for _, query := range []string{
		`UPDATE processing.runs SET attempt_token=NULL WHERE run_id=$1`,
		`UPDATE processing.runs SET result_hash=decode('ff','hex') WHERE run_id=$1`,
		`UPDATE processing.results SET payload_hash=decode('ff','hex') WHERE run_id=$1`,
		`UPDATE processing.results SET schema_version=2 WHERE run_id=$1`,
	} {
		_, constraintErr := pool.Exec(t.Context(), query, run.ID())
		var pgErr *pgconn.PgError
		if !errors.As(constraintErr, &pgErr) || pgErr.Code != "23514" {
			t.Fatal("constraint accepted malformed record", constraintErr)
		}
	}
}

func TestNativeCancellationRequestFencesAttempt(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	_, err := riverpgxv5.New(pool).GetExecutor().JobCancel(t.Context(), &riverdriver.JobCancelParams{
		ID:                execution.JobID,
		Schema:            "processing",
		CancelAttemptedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, attempt, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleExecution) {
		t.Fatal("native cancellation request ignored", err)
	}
}

func TestAtomicResultDeliveryAndNativeCompletion(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	attempt := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	driver := riverpgxv5.New(pool)
	client, err := river.NewClient(driver, &river.Config{Schema: "processing"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := rivertest.WorkContext(t.Context(), client)
	resultID := uuid.New()
	createdAt := time.Now().UTC()
	handoffResult := func(ctx context.Context, tx *postgres.Tx) error {
		if _, saveErr := tx.SaveResult(ctx, attempt, resultID, resultFixture(), createdAt); saveErr != nil {
			return saveErr
		}
		deliveryID, insertErr := tx.InsertDelivery(ctx, run.ID())
		if insertErr != nil {
			return insertErr
		}
		if bindErr := tx.BindDeliveryJob(ctx, attempt, deliveryID); bindErr != nil {
			return bindErr
		}
		return tx.CompleteJob(ctx, run.ID(), domain.PhaseExtract, execution)
	}
	injected := errors.New("rollback after native completion")
	err = repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
		if handoffErr := handoffResult(ctx, tx); handoffErr != nil {
			return handoffErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	assertHandoff := func(wantState, wantNativeState string, wantResults, wantDeliveries int) {
		t.Helper()
		var state, nativeState string
		var results, deliveries int
		readErr := pool.QueryRow(
			ctx,
			`
				SELECT state,
					(SELECT state FROM processing.river_job WHERE id = $2),
					(SELECT count(*) FROM processing.results WHERE run_id = $1),
					(SELECT count(*) FROM processing.river_job WHERE kind = 'deliver_result' AND args->>'run_id' = $3)
				FROM processing.runs WHERE run_id = $1
			`,
			run.ID(),
			execution.JobID,
			run.ID().String(),
		).Scan(&state, &nativeState, &results, &deliveries)
		if readErr != nil ||
			state != wantState ||
			nativeState != wantNativeState ||
			results != wantResults ||
			deliveries != wantDeliveries {
			t.Fatalf("handoff %s/%s/%d/%d: %v", state, nativeState, results, deliveries, readErr)
		}
	}
	assertHandoff("pending", "running", 0, 0)
	if handoffErr := repo.WithinTransaction(ctx, handoffResult); handoffErr != nil {
		t.Fatal(handoffErr)
	}
	assertHandoff("result_pending", "completed", 1, 1)
}

func TestSnoozeReusesNativeAttemptButFencesTimestamp(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	old := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	params := riverdriver.JobSetStateSnoozedAvailable(execution.JobID, time.Now().UTC(), execution.Attempt-1, nil)
	_, err := riverpgxv5.New(pool).GetExecutor().JobSetStateIfRunningMany(
		t.Context(),
		&riverdriver.JobSetStateIfRunningManyParams{
			ID:              []int64{params.ID},
			Attempt:         []*int{params.Attempt},
			ErrData:         [][]byte{nil},
			FinalizedAt:     []*time.Time{nil},
			MetadataDoMerge: []bool{false},
			MetadataUpdates: [][]byte{nil},
			ScheduledAt:     []*time.Time{params.ScheduledAt},
			Schema:          "processing",
			State:           []rivertype.JobState{params.State},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	next := claim(t, pool, "extract", execution.JobID)
	if next.Attempt != execution.Attempt || next.AttemptedAt.Equal(execution.AttemptedAt) {
		t.Fatal("fixture did not reproduce native snooze semantics")
	}
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, old, uuid.New(), resultFixture(), time.Now().UTC())
		return saveErr
	})
	if !errors.Is(err, domain.ErrStaleExecution) {
		t.Fatal("snoozed execution accepted", err)
	}
	newAttempt := reserve(t, repo, run.ID(), domain.PhaseExtract, next, 0)
	if newAttempt.Number != old.Number+1 || newAttempt.Token == old.Token {
		t.Fatal("snooze did not reserve new application attempt")
	}
}

func TestConcurrentReservationSharesCurrentAttempt(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	firstTx := heldTransaction(t, pool)
	_, first, err := repo.WithTx(firstTx).ReserveAttempt(t.Context(), run.ID(), domain.PhaseExtract, execution, 0)
	if err != nil {
		t.Fatal(err)
	}
	var second domain.Attempt
	done := blockedOperation(t, pool, firstTx, func(ctx context.Context, tx pgx.Tx) error {
		var reserveErr error
		_, second, reserveErr = repo.WithTx(tx).ReserveAttempt(ctx, run.ID(), domain.PhaseExtract, execution, 0)
		return reserveErr
	})
	if err := firstTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !first.Equal(second) || first.Number != 1 {
		t.Fatal("concurrent replay advanced application attempt")
	}
}

func TestDeliveryReferenceRequiresResult(t *testing.T) {
	pool, _, _, run, _ := runningFixture(t)
	_, err := pool.Exec(t.Context(), `UPDATE processing.runs SET delivery_job_id=extract_job_id WHERE run_id=$1`, run.ID())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "runs_delivery_shape_chk" {
		t.Fatal("delivery reference without result accepted", err)
	}
}
