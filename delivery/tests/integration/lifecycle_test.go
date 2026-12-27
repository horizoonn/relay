//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

type itemStates struct {
	missing []uuid.UUID
	err     error
}

func (s itemStates) MissingItems(_ context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	var missing []uuid.UUID
	for _, id := range ids {
		for _, absent := range s.missing {
			if id == absent {
				missing = append(missing, id)
			}
		}
	}
	return missing, s.err
}

func TestDeletionBeforeAndAfterSend(t *testing.T) {
	t.Run("delete before insert", func(t *testing.T) {
		ctx, pool, tx, repo := fixture(t)
		owner, item := uuid.New(), uuid.New()
		content := contentStub{
			item:    item,
			entered: make(chan struct{}),
			resume:  make(chan struct{}),
		}
		svc := delivery.NewService(repo, content, tx)
		lifecycle := delivery.NewLifecycle(repo, itemStates{}, tx)
		client, err := svc.Register(ctx, owner, "Laptop")
		if err != nil {
			t.Fatal(err)
		}
		outcome := make(chan error, 1)
		go func() {
			_, _, sendErr := svc.Send(ctx, owner, client.ID, item, "late")
			outcome <- sendErr
		}()
		select {
		case <-content.entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := lifecycle.ApplyDeletion(ctx, item, 4, time.Now()); err != nil {
			t.Fatal(err)
		}
		close(content.resume)
		if err := <-outcome; !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("delayed Send after Delete: %v", err)
		}
		var count int
		if err := pool.QueryRow(
			ctx,
			"SELECT count(*) FROM delivery.send_receipts WHERE owner_id = $1",
			owner,
		).Scan(&count); err != nil ||
			count != 0 {
			t.Fatalf("rejected Send persisted a receipt: count=%d err=%v", count, err)
		}
	})
	t.Run("delete after insert and ACK", func(t *testing.T) {
		ctx, pool, tx, repo := fixture(t)
		owner, item := uuid.New(), uuid.New()
		svc := delivery.NewService(repo, contentStub{item: item}, tx)
		lifecycle := delivery.NewLifecycle(repo, itemStates{}, tx)
		client, err := svc.Register(ctx, owner, "Laptop")
		if err != nil {
			t.Fatal(err)
		}
		id, _, err := svc.Send(ctx, owner, client.ID, item, "received")
		if err != nil {
			t.Fatal(err)
		}
		if ackErr := svc.Ack(ctx, owner, client.ID, id); ackErr != nil {
			t.Fatal(ackErr)
		}
		pending, _, err := svc.Send(ctx, owner, client.ID, item, "pending")
		if err != nil {
			t.Fatal(err)
		}
		for _, version := range []int64{7, 7, 6} {
			if applyErr := lifecycle.ApplyDeletion(ctx, item, version, time.Now()); applyErr != nil {
				t.Fatal(applyErr)
			}
		}
		var version int64
		var count int
		if err := pool.QueryRow(
			ctx,
			"SELECT item_version FROM delivery.item_tombstones WHERE item_id = $1",
			item,
		).Scan(&version); err != nil ||
			version != 7 {
			t.Fatalf("tombstone version: %d, %v", version, err)
		}
		if err := pool.QueryRow(
			ctx,
			"SELECT count(*) FROM delivery.deliveries WHERE item_id = $1 AND state = 'cancelled'",
			item,
		).Scan(&count); err != nil ||
			count != 2 {
			t.Fatalf("cancelled rows: %d, %v", count, err)
		}
		if err := svc.Ack(ctx, owner, client.ID, pending); !errors.Is(err, domain.ErrTransition) {
			t.Fatalf("late ACK: %v", err)
		}
		if replay, created, err := svc.Send(ctx, owner, client.ID, item, "received"); err != nil || created || replay != id {
			t.Fatalf("receipt replay after Delete: %v %v", replay, err)
		}
	})
}

func TestConcurrentLifecycleQuarantineRespectsCapacity(t *testing.T) {
	ctx, pool, tx, repo := fixture(t)
	const partition = 42000
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if _, err := pool.Exec(
			cleanupCtx,
			`DELETE FROM delivery.lifecycle_quarantine WHERE partition = $1`,
			partition,
		); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO delivery.lifecycle_quarantine (partition, record_offset, recorded_at)
		SELECT $1, n, now() FROM generate_series(1, 999) n`, partition); err != nil {
		t.Fatal(err)
	}

	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err = blocker.Exec(ctx, `LOCK TABLE delivery.lifecycle_quarantine IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	lifecycle := delivery.NewLifecycle(repo, itemStates{}, tx)
	outcomes := make(chan error, 2)
	for _, offset := range []int64{1000, 1001} {
		go func() { outcomes <- lifecycle.Quarantine(ctx, partition, offset) }()
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		err = pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_catalog.pg_locks
			WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database())
				AND NOT granted
				AND (locktype = 'advisory' OR relation = 'delivery.lifecycle_quarantine'::regclass)
		`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err = <-outcomes:
			t.Fatalf("quarantine completed before the table lock was released: %v", err)
		case <-ticker.C:
		}
	}
	if err = blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	first, second := <-outcomes, <-outcomes
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, domain.ErrQuarantineFull) {
		t.Fatalf("expected one admission and one full quarantine: %v, %v", first, second)
	}
	if err = lifecycle.Quarantine(ctx, partition, 1); err != nil {
		t.Fatalf("duplicate at capacity: %v", err)
	}
	var count int
	if err = pool.QueryRow(
		ctx,
		`SELECT count(*) FROM delivery.lifecycle_quarantine WHERE partition = $1`,
		partition,
	).Scan(&count); err != nil ||
		count != 1000 {
		t.Fatalf("quarantine size: %d, %v", count, err)
	}
}

func TestReconciliationCancelsOnlyConfirmedAbsence(t *testing.T) {
	ctx, pool, tx, repo := fixture(t)
	owner, item := uuid.New(), uuid.New()
	svc := delivery.NewService(repo, contentStub{item: item}, tx)
	client, err := svc.Register(ctx, owner, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := svc.Send(ctx, owner, client.ID, item, "missed-event")
	if err != nil {
		t.Fatal(err)
	}
	failed := delivery.NewLifecycle(repo, itemStates{err: domain.ErrContentUnavailable}, tx)
	cursor := uuid.Nil()
	if next, _, err := failed.ReconcilePage(ctx, cursor); !errors.Is(err, domain.ErrContentUnavailable) || next != cursor {
		t.Fatalf("outage advanced reconciliation: %v %v", next, err)
	}
	check := func(expected domain.State) {
		t.Helper()
		var state domain.State
		if scanErr := pool.QueryRow(
			ctx,
			"SELECT state FROM delivery.deliveries WHERE id = $1",
			id,
		).Scan(&state); scanErr != nil ||
			state != expected {
			t.Fatalf("state: %s, want %s (%v)", state, expected, scanErr)
		}
	}
	check(domain.Pending)
	live := delivery.NewLifecycle(repo, itemStates{}, tx)
	if _, _, err := live.ReconcilePage(ctx, cursor); err != nil {
		t.Fatal(err)
	}
	check(domain.Pending)
	missing := delivery.NewLifecycle(repo, itemStates{missing: []uuid.UUID{item}}, tx)
	if _, _, err := missing.ReconcilePage(ctx, cursor); err != nil {
		t.Fatal(err)
	}
	check(domain.Cancelled)
}
