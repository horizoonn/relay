//go:build integration

package integration

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

func seedRepublish(
	t *testing.T,
	ctx context.Context,
	f processingRepositoryFixture,
) domain.ProcessingIntent {
	t.Helper()
	intent, err := domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if intentErr := f.repo.CreateProcessingIntent(ctx, intent); intentErr != nil {
			return intentErr
		}
		_, versionErr := f.repo.NextItemEventVersion(ctx, f.item.OwnerID(), f.item.ID())
		return versionErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return intent
}

func TestRepublishCadenceAndConcurrentClaim(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent := seedRepublish(t, ctx, f)
	before, readErr := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if readErr != nil {
		t.Fatal(readErr)
	}
	service := republish.NewService(f.repo, f.tx)
	now := f.now.Add(republish.Interval)
	count, err := service.Batch(ctx, now.Add(-time.Microsecond))
	if err != nil || count != 0 {
		t.Fatal("republished before five minutes", count, err)
	}
	var wg sync.WaitGroup
	var appended atomic.Int32
	failures := make(chan error, 4)
	for range 4 {
		wg.Go(func() { n, batchErr := service.Batch(ctx, now); appended.Add(int32(n)); failures <- batchErr })
	}
	wg.Wait()
	close(failures)
	for batchErr := range failures {
		if batchErr != nil {
			t.Fatal(batchErr)
		}
	}
	if appended.Load() != 1 {
		t.Fatal("concurrent claims duplicated notification", appended.Load())
	}
	count, err = service.Batch(ctx, now.Add(republish.Interval-time.Microsecond))
	if err != nil || count != 0 {
		t.Fatal("republished inside cooldown", count, err)
	}
	count, err = service.Batch(ctx, now.Add(republish.Interval))
	if err != nil || count != 0 {
		t.Fatal("duplicate notification while previous publish is pending", count, err)
	}
	if _, err = f.pool.Exec(ctx, `UPDATE content.outbox SET published_at=$2 WHERE aggregate_id=$1`, f.item.ID(), now); err != nil {
		t.Fatal(err)
	}
	count, err = service.Batch(ctx, now.Add(republish.Interval))
	if err != nil || count != 1 {
		t.Fatal("next due interval did not emit", count, err)
	}
	rows, err := f.pool.Query(
		ctx,
		`SELECT event_id,payload FROM content.outbox WHERE aggregate_id=$1 ORDER BY created_at`,
		f.item.ID(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		var payload []byte
		if err = rows.Scan(&id, &payload); err != nil {
			t.Fatal(err)
		}
		event, decodeErr := events.DecodeProcessingRequested(payload)
		if decodeErr != nil || event.RunID != intent.State().RunID || event.Generation != 1 || event.ItemVersion != 1 {
			t.Fatal("republish changed semantic intent", decodeErr)
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil || len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal("republish did not preserve distinct event receipts", ids, err)
	}
	current, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if err != nil || !reflect.DeepEqual(current.State(), before.State()) {
		t.Fatal("republish changed business state", err)
	}
	var version int64
	if err = f.pool.QueryRow(
		ctx,
		`SELECT event_version FROM content.items WHERE id=$1`,
		f.item.ID(),
	).Scan(&version); err != nil ||
		version != 1 {
		t.Fatal("notification incremented aggregate version", version, err)
	}
}

type republishWriteFault struct{ *contentpg.Repository }

var errRepublishFixture = errors.New("republish rollback fixture")

func (r republishWriteFault) AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error {
	if err := r.Repository.AppendOutbox(ctx, event); err != nil {
		return err
	}
	return errRepublishFixture
}

func TestRepublishClaimAndOutboxRollbackTogether(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	seedRepublish(t, ctx, f)
	now := f.now.Add(republish.Interval)
	if _, err := republish.NewService(republishWriteFault{Repository: f.repo}, f.tx).Batch(ctx, now); !errors.Is(err, errRepublishFixture) {
		t.Fatal(err)
	}
	var untouched bool
	var events int
	err := f.pool.QueryRow(
		ctx,
		`SELECT last_republished_at IS NULL,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1) FROM content.item_processing WHERE item_id=$1`,
		f.item.ID(),
	).Scan(&untouched, &events)
	if err != nil || !untouched || events != 0 {
		t.Fatal("failed append left cooldown or event", untouched, events, err)
	}
	count, err := republish.NewService(f.repo, f.tx).Batch(ctx, now)
	if err != nil || count != 1 {
		t.Fatal("rollback lost eligibility", count, err)
	}
}

func TestRepublishDoesNotBackfillLegacyItems(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	count, err := republish.NewService(f.repo, f.tx).Batch(ctx, f.now.Add(time.Hour))
	if err != nil || count != 0 {
		t.Fatal("legacy item received an intent", count, err)
	}
}

func TestRepublishRechecksGenerationAfterItemLockWait(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent := seedRepublish(t, ctx, f)
	reached, release := make(chan int32, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	held := holdBeforeCommit{
		TxManager: f.tx,
		reached:   reached,
		release:   release,
	}
	changed := intent.State()
	changed.RunID = uuid.New()
	changed.Generation = 2
	changed.RequestedAt = f.now.Add(time.Hour)
	next, err := domain.RestoreProcessingIntent(changed)
	if err != nil {
		t.Fatal(err)
	}
	writer := make(chan error, 1)
	go func() {
		writer <- held.WithinTransaction(ctx, func(ctx context.Context) error {
			if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); lockErr != nil {
				return lockErr
			}
			return f.repo.UpdateProcessingIntent(ctx, next)
		})
	}()
	pid := awaitHeldTransaction(t, ctx, reached)
	done := make(chan error, 1)
	go func() {
		count, batchErr := republish.NewService(f.repo, f.tx).Batch(ctx, f.now.Add(republish.Interval))
		if batchErr == nil && count != 0 {
			batchErr = errors.New("stale generation emitted after lock wait")
		}
		done <- batchErr
	}()
	testutil.WaitForBlocked(t, f.pool, pid)
	unblock()
	if err = <-writer; err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
		f.item.ID(),
	).Scan(&count); err != nil ||
		count != 0 {
		t.Fatal("stale snapshot emitted", count, err)
	}
}

func TestRepublishSkipsItemDeletedDuringLockWait(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	seedRepublish(t, ctx, f)
	reached, release := make(chan int32, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	held := holdBeforeCommit{
		TxManager: f.tx,
		reached:   reached,
		release:   release,
	}
	deleted := make(chan error, 1)
	go func() {
		deleted <- held.WithinTransaction(ctx, func(ctx context.Context) error {
			if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); lockErr != nil {
				return lockErr
			}
			return f.repo.Delete(ctx, f.item.OwnerID(), f.item.ID())
		})
	}()
	pid := awaitHeldTransaction(t, ctx, reached)
	done := make(chan error, 1)
	go func() {
		count, batchErr := republish.NewService(f.repo, f.tx).Batch(ctx, f.now.Add(republish.Interval))
		if batchErr == nil && count != 0 {
			batchErr = errors.New("deleted item emitted after lock wait")
		}
		done <- batchErr
	}()
	testutil.WaitForBlocked(t, f.pool, pid)
	unblock()
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRepublishAfterQuarantine(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	seedRepublish(t, ctx, f)
	service := republish.NewService(f.repo, f.tx)
	now := f.now.Add(republish.Interval)
	if count, err := service.Batch(ctx, now); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE content.outbox SET quarantined_at=$2, quarantine_reason='invalid_event' WHERE aggregate_id=$1`, f.item.ID(), now); err != nil {
		t.Fatal(err)
	}
	if count, err := service.Batch(ctx, now.Add(republish.Interval)); err != nil || count != 1 {
		t.Fatal("quarantine blocked recovery", count, err)
	}
}
