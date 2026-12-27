//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/worker"
)

func TestRetentionExpiresHistoryButPreservesUndeliveredPayload(t *testing.T) {
	pool, repo, run, _, _ := deliveryFixture(t)
	now := time.Now().UTC()
	old := now.Add(-worker.RetentionPeriod - time.Hour)
	_, _, terminal, _, _ := deliveryFixture(t)
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE processing.runs SET created_at=$2,updated_at=$2,completed_at=$2,state='completed' WHERE run_id=$1`,
		terminal.ID(),
		old,
	); err != nil {
		t.Fatal(err)
	}
	_, _, _, expired, execution := runningFixture(t)
	replacementNativeState(t, pool, execution.JobID, "cancelled")
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if err := tx.RecordCancellation(ctx, expired.ItemID(), 1, old); err != nil {
			return err
		}
		_, err := tx.CancelRun(ctx, expired.ID(), time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE processing.runs SET created_at=$2,updated_at=$2,completed_at=$2 WHERE run_id=$1`,
		expired.ID(),
		old,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE processing.inbox SET received_at=$2 WHERE item_id=$1`,
		expired.ItemID(),
		old,
	); err != nil {
		t.Fatal(err)
	}
	stats, err := repo.PruneExpired(t.Context(), now.Add(-worker.RetentionPeriod), worker.RetentionBatchSize)
	if err != nil || stats.Runs != 1 || stats.Inbox != 1 || stats.Cancellations != 1 {
		t.Fatal(stats, err)
	}
	var payloads, runs int
	err = pool.QueryRow(
		t.Context(),
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id IN ($1,$2)),(SELECT count(*) FROM processing.runs WHERE run_id=$3)`,
		run.ID(),
		terminal.ID(),
		expired.ID(),
	).Scan(&payloads, &runs)
	if err != nil || payloads != 2 || runs != 0 {
		t.Fatal("age cleanup lost undelivered state", payloads, runs, err)
	}
}

func TestRetentionBatchBoundaryAndRollback(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-worker.RetentionPeriod)
	itemID := uuid.New()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(ctx, `DELETE FROM processing.inbox WHERE item_id=$1`, itemID)
	})
	if _, err := pool.Exec(
		t.Context(),
		`
			INSERT INTO processing.inbox (
				event_id, event_type, item_id, item_version, run_id, generation, deleted_generation,
				received_at
			)
			SELECT gen_random_uuid(), 'content.item.deleted.v1', $1, n, NULL, 0, n, $2
			FROM generate_series(1, 103) n
		`,
		itemID,
		cutoff.Add(-time.Microsecond),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(
		t.Context(),
		`
			INSERT INTO processing.inbox (
				event_id, event_type, item_id, item_version, run_id, generation, deleted_generation,
				received_at
			)
			VALUES (gen_random_uuid(), 'content.item.deleted.v1', $1, 104, NULL, 0, 104, $2)
		`,
		itemID,
		cutoff,
	); err != nil {
		t.Fatal(err)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		if _, pruneErr := tx.PruneExpired(ctx, cutoff, worker.RetentionBatchSize); pruneErr != nil {
			return pruneErr
		}
		return errReconciliationFixture
	})
	if !errors.Is(err, errReconciliationFixture) {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(
		t.Context(),
		`SELECT count(*) FROM processing.inbox WHERE item_id=$1`,
		itemID,
	).Scan(&count); err != nil || count != 104 {
		t.Fatal("rollback partially expired inbox", count, err)
	}
	for _, want := range []int64{100, 3, 0} {
		stats, pruneErr := repo.PruneExpired(t.Context(), cutoff, worker.RetentionBatchSize)
		if pruneErr != nil || stats.Inbox != want {
			t.Fatal(stats, want, pruneErr)
		}
	}
	if err := pool.QueryRow(
		t.Context(),
		`SELECT count(*) FROM processing.inbox WHERE item_id=$1`,
		itemID,
	).Scan(&count); err != nil || count != 1 {
		t.Fatal("boundary inbox row expired too early", count, err)
	}
}
