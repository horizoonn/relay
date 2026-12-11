//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/usecase/ingestion"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

type failingIngestionStore struct {
	store ingestion.Store
	after bool
}

func (s failingIngestionStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, ingestion.Transaction) error,
) error {
	return s.store.WithinTransaction(ctx, func(ctx context.Context, tx ingestion.Transaction) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		if s.after {
			return errors.New("failure before commit")
		}
		return nil
	})
}

func TestProductionIngestionRollbackReplayAndDeletion(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	repo, _ := testRepo(t, pool)
	store := postgres.NewTxStore(repo, func(tx *postgres.Tx) ingestion.Transaction { return tx })
	service := ingestion.NewService(store)
	run, receipt := fixture(t)
	snapshot := run.Snapshot()
	snapshot.Generation = 2
	run = restoreRunForTest(t, snapshot)
	receipt.Generation = 2
	cleanupRun(t, pool, run)
	if rollbackErr := ingestion.NewService(failingIngestionStore{
		store: store,
		after: true,
	}).Accept(ctx, receipt); rollbackErr == nil {
		t.Fatal("expected rollback")
	}
	if i, r, j := counts(t, pool, run); i != 0 || r != 0 || j != 0 {
		t.Fatalf("handoff partially persisted: %d/%d/%d", i, r, j)
	}
	for range 2 {
		if acceptErr := service.Accept(ctx, receipt); acceptErr != nil {
			t.Fatal(acceptErr)
		}
	}
	if i, r, j := counts(t, pool, run); i != 1 || r != 1 || j != 1 {
		t.Fatalf("replay duplicated handoff: %d/%d/%d", i, r, j)
	}
	deleted := receipt
	deleted.EventID = uuid.New()
	deleted.EventType = domain.EventItemDeleted
	deleted.ItemVersion++
	deleted.RunID = uuid.Nil()
	deleted.Generation = 0
	deleted.DeletedGeneration = run.Generation()
	for range 2 {
		if deleteErr := service.Accept(ctx, deleted); deleteErr != nil {
			t.Fatal(deleteErr)
		}
	}
	err := repo.WithinTransaction(ctx, func(ctx context.Context, tx *postgres.Tx) error {
		stored, readErr := tx.GetRun(ctx, run.ID())
		if readErr != nil {
			return readErr
		}
		if stored.State() != domain.RunCancelled {
			return errors.New("run not cancelled")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var state string
	if err := pool.QueryRow(
		ctx,
		`SELECT state::text FROM processing.river_job WHERE args->>'run_id'=$1`,
		run.ID().String(),
	).Scan(&state); err != nil ||
		state != "cancelled" {
		t.Fatal("native job not cancelled", state, err)
	}
	late, lateReceipt := fixture(t)
	lateSnapshot := late.Snapshot()
	lateSnapshot.ItemID = run.ItemID()
	late = restoreRunForTest(t, lateSnapshot)
	lateReceipt.ItemID = run.ItemID()
	lateReceipt.RunID = late.ID()
	if err := service.Accept(ctx, lateReceipt); err != nil {
		t.Fatal(err)
	}
	if i, r, j := counts(t, pool, late); i != 3 || r != 1 || j != 0 {
		t.Fatalf("late request revived deleted work: %d/%d/%d", i, r, j)
	}
}

func TestProductionIngestionConflictRollsBackCleanly(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	repo, _ := testRepo(t, pool)
	store := postgres.NewTxStore(repo, func(tx *postgres.Tx) ingestion.Transaction { return tx })
	service := ingestion.NewService(store)
	run, receipt := fixture(t)
	cleanupRun(t, pool, run)
	if err := service.Accept(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.EventID = uuid.New()
	receipt.RunID = uuid.New()
	if err := service.Accept(ctx, receipt); !errors.Is(err, domain.ErrRunConflict) {
		t.Fatalf("expected conflict error, got %v", err)
	}
	if i, r, j := counts(t, pool, run); i != 1 || r != 1 || j != 1 {
		t.Fatalf("conflict left partial inbox: %d/%d/%d", i, r, j)
	}
}

func TestDeletionSkipsForeignNativeJobReference(t *testing.T) {
	for _, path := range []string{"ingestion", "workflow"} {
		t.Run(path, func(t *testing.T) {
			pool, repo, _, run, _ := runningFixture(t)
			_, _, _, _, foreign := runningFixture(t)
			if _, err := pool.Exec(
				t.Context(),
				`UPDATE processing.runs SET extract_job_id=$2 WHERE run_id=$1`,
				run.ID(),
				foreign.JobID,
			); err != nil {
				t.Fatal(err)
			}
			if path == "ingestion" {
				now := time.Now().UTC()
				receipt := domain.InboxReceipt{
					EventID:           uuid.New(),
					EventType:         domain.EventItemDeleted,
					ItemID:            run.ItemID(),
					ItemVersion:       2,
					DeletedGeneration: 2,
					ReceivedAt:        now,
				}
				store := postgres.NewTxStore(repo, func(tx *postgres.Tx) ingestion.Transaction { return tx })
				if err := ingestion.NewService(store).Accept(t.Context(), receipt); err != nil {
					t.Fatal(err)
				}
			} else {
				store := postgres.NewTxStore(repo, func(tx *postgres.Tx) workflow.Transaction { return tx })
				err := store.WithinTransaction(t.Context(), func(ctx context.Context, tx workflow.Transaction) error {
					if _, err := tx.CancelRun(ctx, run.ID(), time.Now().UTC()); err != nil {
						return err
					}
					return tx.CancelJob(ctx, run.ID(), domain.PhaseExtract, foreign.JobID)
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if replacementRun(t, repo, run.ID()).State() != domain.RunCancelled {
				t.Fatal("application cleanup did not commit")
			}
			var state string
			var requested bool
			if err := pool.QueryRow(
				t.Context(),
				`SELECT state::text,metadata ? 'cancel_attempted_at' FROM processing.river_job WHERE id=$1`,
				foreign.JobID,
			).Scan(&state, &requested); err != nil ||
				state != "running" ||
				requested {
				t.Fatal("deletion cancelled foreign native job", state, requested, err)
			}
		})
	}
}
