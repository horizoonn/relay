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
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
)

func unboundFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, *riverqueue.Queue, domain.Run) {
	t.Helper()
	pool := testPool(t)
	repo, queue := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, inboxErr := tx.RecordInbox(ctx, receipt); inboxErr != nil {
			return inboxErr
		}
		_, createErr := tx.CreateRun(ctx, run)
		return createErr
	}); err != nil {
		t.Fatal(err)
	}
	return pool, repo, queue, run
}

func TestInboxRejectsSemanticGenerationConflict(t *testing.T) {
	for _, eventType := range []domain.EventType{domain.EventProcessingRequested, domain.EventItemDeleted} {
		t.Run(string(eventType), func(t *testing.T) {
			pool := testPool(t)
			repo, _ := testRepo(t, pool)
			run, receipt := fixture(t)
			cleanupRun(t, pool, run)
			if eventType == domain.EventItemDeleted {
				receipt.EventType, receipt.RunID, receipt.Generation, receipt.DeletedGeneration = eventType, uuid.Nil(), 0, 1
			}
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, recordErr := tx.RecordInbox(ctx, receipt)
				return recordErr
			}); err != nil {
				t.Fatal(err)
			}
			replay := receipt
			replay.ReceivedAt = replay.ReceivedAt.Add(time.Second)
			if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				changed, recordErr := tx.RecordInbox(ctx, replay)
				if recordErr == nil && changed {
					return errors.New("semantic repeat inserted again")
				}
				return recordErr
			}); err != nil {
				t.Fatal(err)
			}
			conflicting := receipt
			if eventType == domain.EventProcessingRequested {
				conflicting.Generation++
			} else {
				conflicting.DeletedGeneration++
			}
			err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
				_, recordErr := tx.RecordInbox(ctx, conflicting)
				return recordErr
			})
			if !errors.Is(err, domain.ErrReceiptConflict) {
				t.Fatal("generation conflict ignored", err)
			}
			var generation, deleted int64
			if err := pool.QueryRow(
				t.Context(),
				`SELECT generation,deleted_generation FROM processing.inbox WHERE event_id=$1`,
				receipt.EventID,
			).Scan(&generation, &deleted); err != nil ||
				generation != receipt.Generation ||
				deleted != receipt.DeletedGeneration {
				t.Fatal("conflict changed initial receipt", err)
			}
		})
	}
}

func TestConcurrentInboxGenerationConflictAndRollback(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	first := heldTransaction(t, pool)
	if _, err := repo.WithTx(first).RecordInbox(t.Context(), receipt); err != nil {
		t.Fatal(err)
	}
	conflicting := receipt
	conflicting.Generation++
	done := blockedOperation(t, pool, first, func(ctx context.Context, tx pgx.Tx) error {
		_, recordErr := repo.WithTx(tx).RecordInbox(ctx, conflicting)
		return recordErr
	})
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, domain.ErrReceiptConflict) {
		t.Fatal("concurrent conflict was not rejected", err)
	}
	injected := errors.New("rollback inbox")
	receipt.EventID = uuid.New()
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, recordErr := tx.RecordInbox(ctx, receipt); recordErr != nil {
			return recordErr
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(
		t.Context(),
		`SELECT count(*) FROM processing.inbox WHERE event_id=$1`,
		receipt.EventID,
	).Scan(&count); err != nil ||
		count != 0 {
		t.Fatal("rollback retained semantic receipt", err)
	}
}

func TestInboxGenerationSQLConstraints(t *testing.T) {
	pool := testPool(t)
	_, receipt := fixture(t)
	for _, values := range []struct {
		event               domain.EventType
		runID               any
		generation, deleted int64
	}{
		{event: domain.EventProcessingRequested, runID: receipt.RunID, generation: 0, deleted: 0},
		{event: domain.EventProcessingRequested, runID: receipt.RunID, generation: 1, deleted: 1},
		{event: domain.EventItemDeleted, runID: nil, generation: 0, deleted: 0},
		{event: domain.EventItemDeleted, runID: nil, generation: 1, deleted: 1},
	} {
		_, err := pool.Exec(
			t.Context(),
			`INSERT INTO processing.inbox(event_id,event_type,item_id,item_version,run_id,generation,deleted_generation,received_at) VALUES($1,$2,$3,1,$4,$5,$6,now())`,
			uuid.New(),
			values.event,
			receipt.ItemID,
			values.runID,
			values.generation,
			values.deleted,
		)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatal("SQL accepted invalid receipt shape", err)
		}
	}
}

func TestInitialBindingsRejectInvalidNativeCandidates(t *testing.T) {
	for _, phase := range []domain.Phase{domain.PhaseExtract, domain.PhaseDeliver} {
		for _, candidate := range []string{"wrong-kind", "wrong-queue", "foreign-run", "missing", "cancelled"} {
			t.Run(string(phase)+"/"+candidate, func(t *testing.T) {
				pool, repo, queue, run, extract := initialBindingFixture(t, phase)
				before := replacementRun(t, repo, run.ID())
				client, clientErr := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "processing"})
				if clientErr != nil {
					t.Fatal(clientErr)
				}
				err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
					id := int64(9223372036854775807)
					if candidate != "missing" {
						argID := run.ID()
						if candidate == "foreign-run" {
							argID = uuid.New()
						}
						var args river.JobArgs = riverqueue.ExtractArgs{RunID: argID}
						name := "extract"
						if phase == domain.PhaseDeliver {
							args, name = riverqueue.DeliverArgs{RunID: argID}, "deliver"
						}
						if candidate == "wrong-kind" {
							if phase == domain.PhaseExtract {
								args, name = riverqueue.DeliverArgs{RunID: argID}, "deliver"
							} else {
								args, name = riverqueue.ExtractArgs{RunID: argID}, "extract"
							}
						}
						if candidate == "wrong-queue" {
							name = "unexpected"
						}
						inserted, insertErr := client.InsertTx(t.Context(), tx, args, &river.InsertOpts{Queue: name})
						if insertErr != nil {
							return insertErr
						}
						id = inserted.Job.ID
						if candidate == "cancelled" {
							if cancelErr := queue.CancelJob(t.Context(), tx, id); cancelErr != nil {
								return cancelErr
							}
						}
					}
					if phase == domain.PhaseExtract {
						return repo.WithTx(tx).BindExtractJob(t.Context(), run.ID(), id)
					}
					return repo.WithTx(tx).BindDeliveryJob(t.Context(), extract, id)
				})
				want := domain.ErrStaleExecution
				if candidate == "missing" {
					want = pgx.ErrNoRows
				}
				if !errors.Is(err, want) {
					t.Fatal("invalid native candidate accepted", err)
				}
				if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
					t.Fatal("rejected binding mutated run")
				}
			})
		}
	}
}

func TestInitialBindingReplayDoesNotRewriteRun(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	before := replacementRun(t, repo, run.ID())
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.BindExtractJob(ctx, run.ID(), execution.JobID)
	}); err != nil {
		t.Fatal("running reference replay rejected", err)
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM processing.river_job WHERE id=$1`, execution.JobID); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.BindExtractJob(ctx, run.ID(), execution.JobID)
	}); err != nil {
		t.Fatal("history-free replay rejected", err)
	}
	if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
		t.Fatal("binding replay rewrote timestamps/state")
	}
}

func TestInitialExtractBindingSerializesWithDeletion(t *testing.T) {
	pool, repo, _, run := unboundFixture(t)
	first := heldTransaction(t, pool)
	if err := repo.WithTx(first).RecordCancellation(t.Context(), run.ItemID(), run.Generation(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	done := blockedOperation(t, pool, first, func(ctx context.Context, tx pgx.Tx) error {
		wrapped := repo.WithTx(tx)
		id, insertErr := wrapped.InsertExtract(ctx, run.ID())
		if insertErr != nil {
			return insertErr
		}
		return wrapped.BindExtractJob(ctx, run.ID(), id)
	})
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, domain.ErrRunCancelled) {
		t.Fatal("late initial binding passed deletion", err)
	}
	if actual := replacementRun(t, repo, run.ID()); actual.ExtractJobID() != 0 {
		t.Fatal("deleted target bound to job")
	}
	_, _, jobs := counts(t, pool, run)
	if jobs != 0 {
		t.Fatal("cancelled binding left orphan native job")
	}
}

func initialBindingFixture(
	t *testing.T,
	phase domain.Phase,
) (*pgxpool.Pool, *postgres.Repository, *riverqueue.Queue, domain.Run, domain.Attempt) {
	t.Helper()
	if phase == domain.PhaseExtract {
		pool, repo, queue, run := unboundFixture(t)
		return pool, repo, queue, run, domain.Attempt{}
	}
	pool, repo, queue, run, execution := runningFixture(t)
	extract := reserve(t, repo, run.ID(), domain.PhaseExtract, execution, 0)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, saveErr := tx.SaveResult(ctx, extract, uuid.New(), resultFixture(), run.CreatedAt())
		return saveErr
	}); err != nil {
		t.Fatal(err)
	}
	return pool, repo, queue, run, extract
}

func TestInitialBindingsRejectRunningAndTerminalCandidates(t *testing.T) {
	for _, phase := range []domain.Phase{domain.PhaseExtract, domain.PhaseDeliver} {
		for _, state := range []string{"running", "completed", "discarded", "cancel-requested"} {
			t.Run(string(phase)+"/"+state, func(t *testing.T) {
				pool, repo, _, run, extract := initialBindingFixture(t, phase)
				var id int64
				if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					var insertErr error
					if phase == domain.PhaseExtract {
						id, insertErr = tx.InsertExtract(ctx, run.ID())
					} else {
						id, insertErr = tx.InsertDelivery(ctx, run.ID())
					}
					return insertErr
				}); err != nil {
					t.Fatal(err)
				}
				name := "extract"
				if phase == domain.PhaseDeliver {
					name = "deliver"
				}
				_ = claim(t, pool, name, id)
				if state == "cancel-requested" {
					if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
						return tx.CancelJob(ctx, run.ID(), phase, id)
					}); err != nil {
						t.Fatal(err)
					}
				} else if state != "running" {
					replacementNativeState(t, pool, id, state)
				}
				err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
					if phase == domain.PhaseExtract {
						return tx.BindExtractJob(ctx, run.ID(), id)
					}
					return tx.BindDeliveryJob(ctx, extract, id)
				})
				want := domain.ErrStaleExecution
				if state == "cancel-requested" {
					want = domain.ErrJobRunnable
				}
				if !errors.Is(err, want) {
					t.Fatal("nonqueued candidate accepted", err)
				}
				current := replacementRun(t, repo, run.ID())
				if phase == domain.PhaseExtract &&
					current.ExtractJobID() != 0 ||
					phase == domain.PhaseDeliver &&
						current.DeliveryJobID() != 0 {
					t.Fatal("invalid candidate bound to run")
				}
			})
		}
	}
}

func TestDeliveryBindingReplayPreservesReceiptAndTimestamp(t *testing.T) {
	pool, repo, _, run, extract := initialBindingFixture(t, domain.PhaseDeliver)
	var id int64
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		var insertErr error
		id, insertErr = tx.InsertDelivery(ctx, run.ID())
		if insertErr != nil {
			return insertErr
		}
		return tx.BindDeliveryJob(ctx, extract, id)
	}); err != nil {
		t.Fatal(err)
	}
	before := replacementRun(t, repo, run.ID())
	_ = claim(t, pool, "deliver", id)
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.BindDeliveryJob(ctx, extract, id)
	}); err != nil {
		t.Fatal("matching delivery replay rejected", err)
	}
	if actual := replacementRun(t, repo, run.ID()); !reflect.DeepEqual(actual, before) {
		t.Fatal("delivery replay rewrote receipt/state/timestamp")
	}
}

func TestHandoffRejectsChangedEventGeneration(t *testing.T) {
	pool, repo, _, run, _ := runningFixture(t)
	var receipt domain.InboxReceipt
	if err := pool.QueryRow(
		t.Context(),
		`SELECT event_id,event_type,item_id,item_version,run_id,generation,deleted_generation,received_at FROM processing.inbox WHERE run_id=$1`,
		run.ID(),
	).Scan(
		&receipt.EventID,
		&receipt.EventType,
		&receipt.ItemID,
		&receipt.ItemVersion,
		&receipt.RunID,
		&receipt.Generation,
		&receipt.DeletedGeneration,
		&receipt.ReceivedAt,
	); err != nil {
		t.Fatal(err)
	}
	snapshot := run.Snapshot()
	snapshot.Generation++
	incoming := restoreRunForTest(t, snapshot)
	receipt.Generation = incoming.Generation()
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return handoff(ctx, tx, incoming, receipt)
	})
	if !errors.Is(err, domain.ErrReceiptConflict) {
		t.Fatal("changed event generation treated as replay", err)
	}
	inbox, runs, jobs := counts(t, pool, run)
	if inbox != 1 || runs != 1 || jobs != 1 {
		t.Fatal("generation conflict created handoff side effects")
	}
}
