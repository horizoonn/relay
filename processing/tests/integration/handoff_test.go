//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("RELAY_PROCESSING_TEST_DATABASE_URL must point to an isolated migrated Processing database")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("invalid test connection settings")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal("test PostgreSQL unavailable")
	}
	return pool
}

func testRepo(t *testing.T, pool *pgxpool.Pool) (*postgres.Repository, *riverqueue.Queue) {
	t.Helper()
	queue, err := riverqueue.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewRepository(pool, queue, 5*time.Second), queue
}

func fixture(t *testing.T) (domain.Run, domain.InboxReceipt) {
	t.Helper()
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	receipt := domain.InboxReceipt{
		EventID:     uuid.New(),
		EventType:   domain.EventProcessingRequested,
		ItemID:      run.ItemID(),
		ItemVersion: 1,
		RunID:       run.ID(),
		Generation:  run.Generation(),
		ReceivedAt:  run.CreatedAt(),
	}
	return run, receipt
}

func cleanupRun(t *testing.T, pool *pgxpool.Pool, run domain.Run) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, `DELETE FROM processing.river_job WHERE args->>'run_id'=$1`, run.ID().String())
		if err != nil {
			t.Error(err)
		}
		_, err = pool.Exec(ctx, `DELETE FROM processing.inbox WHERE item_id=$1`, run.ItemID())
		if err != nil {
			t.Error(err)
		}
		_, err = pool.Exec(ctx, `DELETE FROM processing.runs WHERE item_id=$1`, run.ItemID())
		if err != nil {
			t.Error(err)
		}
		_, err = pool.Exec(ctx, `DELETE FROM processing.cancellations WHERE item_id=$1`, run.ItemID())
		if err != nil {
			t.Error(err)
		}
	})
}

func handoff(
	ctx context.Context,
	tx *postgres.Tx,
	run domain.Run,
	receipt domain.InboxReceipt,
) error {
	newEvent, err := tx.RecordInbox(ctx, receipt)
	if err != nil || !newEvent {
		return err
	}
	newRun, err := tx.CreateRun(ctx, run)
	if err != nil || !newRun {
		return err
	}
	id, err := tx.InsertExtract(ctx, run.ID())
	if err != nil {
		return err
	}
	return tx.BindExtractJob(ctx, run.ID(), id)
}

func counts(t *testing.T, pool *pgxpool.Pool, run domain.Run) (int, int, int) {
	t.Helper()
	var inbox, runs, jobs int
	err := pool.QueryRow(
		t.Context(),
		`SELECT
 (SELECT count(*) FROM processing.inbox WHERE item_id=$1),
 (SELECT count(*) FROM processing.runs WHERE item_id=$1),
 (SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$2)`,
		run.ItemID(),
		run.ID().String(),
	).Scan(&inbox, &runs, &jobs)
	if err != nil {
		t.Fatal(err)
	}
	return inbox, runs, jobs
}

func TestHandoffRollbackReplayAndQueueCleanup(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	injected := errors.New("injected rollback")
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if handoffErr := handoff(ctx, tx, run, receipt); handoffErr != nil {
			return handoffErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	a, b, c := counts(t, pool, run)
	if a != 0 || b != 0 || c != 0 {
		t.Fatalf("rollback: %d/%d/%d", a, b, c)
	}
	for range 2 {
		if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			return handoff(ctx, tx, run, receipt)
		}); err != nil {
			t.Fatal(err)
		}
	}
	receipt.EventID = uuid.New()
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return handoff(ctx, tx, run, receipt)
	}); err != nil {
		t.Fatal(err)
	}
	a, b, c = counts(t, pool, run)
	if a != 2 || b != 1 || c != 1 {
		t.Fatalf("replay: %d/%d/%d", a, b, c)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		stored, err := repo.WithTx(tx).GetRun(t.Context(), run.ID())
		if err != nil {
			return err
		}
		if stored.ExtractJobID() <= 0 {
			return errors.New("queue job not bound")
		}
		var kind, queueName string
		var args []byte
		err = tx.QueryRow(
			t.Context(),
			`SELECT kind,queue,args FROM processing.river_job WHERE id=$1`,
			stored.ExtractJobID(),
		).Scan(&kind, &queueName, &args)
		if err != nil {
			return err
		}
		expected := fmt.Sprintf(`{"run_id": "%s"}`, run.ID())
		if kind != "extract_web" || queueName != "extract" || string(args) != expected {
			return errors.New("unexpected queue args")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(
		t.Context(),
		`DELETE FROM processing.river_job WHERE args->>'run_id'=$1`,
		run.ID().String(),
	); err != nil {
		t.Fatal(err)
	}
	receipt.EventID = uuid.New()
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return handoff(ctx, tx, run, receipt)
	}); err != nil {
		t.Fatal(err)
	}
	_, b, c = counts(t, pool, run)
	if b != 1 || c != 0 {
		t.Fatal("River cleanup erased application dedup")
	}
}

func TestConcurrentRunReplay(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	firstTx := heldTransaction(t, pool)
	if err := handoff(t.Context(), repo.WithTx(firstTx), run, receipt); err != nil {
		t.Fatal(err)
	}
	event := receipt
	event.EventID = uuid.New()
	done := blockedOperation(t, pool, firstTx, func(ctx context.Context, tx pgx.Tx) error {
		return handoff(ctx, repo.WithTx(tx), run, event)
	})
	if err := firstTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	a, b, c := counts(t, pool, run)
	if a != 2 || b != 1 || c != 1 {
		t.Fatalf("concurrency: %d/%d/%d", a, b, c)
	}
}

func TestIdentityConflicts(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, err := tx.RecordInbox(ctx, receipt); err != nil {
			return err
		}
		_, err := tx.CreateRun(ctx, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mismatched := receipt
	mismatched.ItemID = uuid.New()
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, err := tx.RecordInbox(ctx, mismatched)
		return err
	})
	if !errors.Is(err, domain.ErrReceiptConflict) {
		t.Fatalf("event collision: %v", err)
	}
	for _, change := range []func(*domain.RunSnapshot){
		func(r *domain.RunSnapshot) { r.ID = uuid.New() },
		func(r *domain.RunSnapshot) { r.Generation++ },
		func(r *domain.RunSnapshot) { r.ItemID = uuid.New() },
	} {
		snapshot := run.Snapshot()
		change(&snapshot)
		different := restoreRunForTest(t, snapshot)
		err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			_, err := tx.CreateRun(ctx, different)
			return err
		})
		if !errors.Is(err, domain.ErrRunConflict) {
			t.Fatalf("run collision: %v", err)
		}
	}
}

func TestCancellationBeforeRequestAndMonotonicGeneration(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, _ := fixture(t)
	cleanupRun(t, pool, run)
	for _, generation := range []int64{2, 1, 2} {
		if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
			return tx.RecordCancellation(ctx, run.ItemID(), generation, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, err := tx.CreateRun(ctx, run)
		return err
	})
	if !errors.Is(err, domain.ErrRunCancelled) {
		t.Fatalf("late request: %v", err)
	}
	var generation int64
	if err := pool.QueryRow(
		t.Context(),
		`SELECT deleted_generation FROM processing.cancellations WHERE item_id=$1`,
		run.ItemID(),
	).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != 2 {
		t.Fatal("older delete decreased cancellation boundary")
	}
	snapshot := run.Snapshot()
	snapshot.Generation = 3
	run = restoreRunForTest(t, snapshot)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, err := tx.CreateRun(ctx, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionSoftCapAndDuplicatesBypassIt(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	var initial int
	if err := pool.QueryRow(
		t.Context(),
		`SELECT count(*) FROM processing.runs WHERE state NOT IN ('completed','cancelled')`,
	).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	if initial != 0 {
		t.Fatal("admission test requires empty isolated database")
	}
	seed, _ := fixture(t)
	cleanupRun(t, pool, seed)
	_, err := pool.Exec(
		t.Context(),
		`INSERT INTO processing.runs(run_id,item_id,generation,operation,state,created_at,updated_at)
 SELECT gen_random_uuid(),$1,n,'extract_web','pending',now(),now() FROM generate_series(1,$2) n`,
		seed.ItemID(),
		domain.MaxUnfinishedRuns,
	)
	if err != nil {
		t.Fatal(err)
	}
	candidate, _ := fixture(t)
	cleanupRun(t, pool, candidate)
	err = repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, createErr := tx.CreateRun(ctx, candidate)
		return createErr
	})
	if !errors.Is(err, domain.ErrBacklogFull) {
		t.Fatal("admission cap did not reject new run", err)
	}

	err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		if readErr := tx.QueryRow(
			t.Context(),
			`SELECT run_id FROM processing.runs WHERE item_id=$1 AND generation=1`,
			seed.ItemID(),
		).Scan(&id); readErr != nil {
			return readErr
		}
		existing, restoreErr := domain.NewRun(id, seed.ItemID(), 1, seed.CreatedAt())
		if restoreErr != nil {
			return restoreErr
		}
		created, createErr := repo.WithTx(tx).CreateRun(t.Context(), existing)
		if created {
			return errors.New("duplicate created at capacity")
		}
		return createErr
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSchemaConstraints(t *testing.T) {
	pool := testPool(t)
	run, _ := fixture(t)
	cases := []struct {
		query      string
		args       []any
		constraint string
	}{
		{
			query:      `INSERT INTO processing.runs(run_id,item_id,generation,operation,state,created_at,updated_at) VALUES($1,$2,0,'extract_web','pending',now(),now())`,
			args:       []any{run.ID(), run.ItemID()},
			constraint: "runs_generation_chk",
		},
		{
			query:      `INSERT INTO processing.runs(run_id,item_id,generation,operation,state,created_at,updated_at) VALUES($1,$2,1,'extract_web','running',now(),now())`,
			args:       []any{run.ID(), run.ItemID()},
			constraint: "runs_state_chk",
		},
		{
			query:      `INSERT INTO processing.runs(run_id,item_id,generation,operation,state,created_at,updated_at) VALUES($1,$2,1,'extract_web','completed',now(),now())`,
			args:       []any{run.ID(), run.ItemID()},
			constraint: "runs_time_shape_chk",
		},
		{
			query:      `INSERT INTO processing.inbox(event_id,item_id,item_version,event_type,received_at) VALUES($1,$2,1,'content.processing.requested.v1',now())`,
			args:       []any{uuid.New(), run.ItemID()},
			constraint: "inbox_event_shape_chk",
		},
		{
			query:      `INSERT INTO processing.cancellations(item_id,deleted_generation,received_at) VALUES($1,0,now())`,
			args:       []any{run.ItemID()},
			constraint: "cancellations_generation_chk",
		},
	}
	for _, tc := range cases {
		err := pgx.BeginFunc(
			t.Context(),
			pool,
			func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), tc.query, tc.args...); return err },
		)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tc.constraint {
			t.Fatalf("%s: %v", tc.constraint, err)
		}
	}
}

func TestDeletedRequestReceiptCanCommitWithoutQueueJob(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, err := tx.RecordInbox(ctx, receipt); err != nil {
			return err
		}
		_, err := tx.CreateRun(ctx, run)
		if !errors.Is(err, domain.ErrRunCancelled) {
			return fmt.Errorf("expected cancellation: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	inbox, runs, jobs := counts(t, pool, run)
	if inbox != 1 || runs != 0 || jobs != 0 {
		t.Fatalf("cancelled handoff: %d/%d/%d", inbox, runs, jobs)
	}
}
