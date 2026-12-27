//go:build integration

package integration

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/capture"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
)

var errProcessingUsecaseFailure = errors.New("injected processing usecase failure")

type processingWriteFault struct {
	*contentpg.Repository
	step   string
	itemID uuid.UUID
}

func (f *processingWriteFault) CreateProcessingIntent(
	ctx context.Context,
	intent domain.ProcessingIntent,
) error {
	f.itemID = intent.State().ItemID
	if intentErr := f.Repository.CreateProcessingIntent(ctx, intent); intentErr != nil {
		return intentErr
	}
	if f.step == "intent" {
		return errProcessingUsecaseFailure
	}
	return nil
}

func (f *processingWriteFault) NextItemEventVersion(
	ctx context.Context,
	owner, id uuid.UUID,
) (int64, error) {
	version, err := f.Repository.NextItemEventVersion(ctx, owner, id)
	if err == nil && f.step == "version" {
		return 0, errProcessingUsecaseFailure
	}
	return version, err
}

func (f *processingWriteFault) AppendOutbox(ctx context.Context, event usecase.OutboxEvent) error {
	if outboxErr := f.Repository.AppendOutbox(ctx, event); outboxErr != nil {
		return outboxErr
	}
	if f.step == "outbox" {
		return errProcessingUsecaseFailure
	}
	return nil
}

func (f *processingWriteFault) CreateItemTombstone(
	ctx context.Context,
	record usecase.ItemTombstone,
) error {
	if tombstoneErr := f.Repository.CreateItemTombstone(ctx, record); tombstoneErr != nil {
		return tombstoneErr
	}
	if f.step == "tombstone" {
		return errProcessingUsecaseFailure
	}
	return nil
}

type captureReceiptFault struct{ *contentpg.Repository }

func (f captureReceiptFault) Complete(ctx context.Context, params capture.CompleteParams) error {
	if stepErr := f.Repository.Complete(ctx, params); stepErr != nil {
		return stepErr
	}
	return errProcessingUsecaseFailure
}

type physicalDeleteFault struct{ *contentpg.Repository }

func (f physicalDeleteFault) Delete(ctx context.Context, owner, id uuid.UUID) error {
	if deleteErr := f.Repository.Delete(ctx, owner, id); deleteErr != nil {
		return deleteErr
	}
	return errProcessingUsecaseFailure
}

func TestCaptureUsecaseCreatesOnlyNewURLProcessing(t *testing.T) {
	pool, ctx := testPool(t)
	owner := uuid.New()
	cleanupOwner(t, pool, owner)
	tx := postgres.NewTxManager(pool)
	repo := newTestRepository(tx.Executor, 5*time.Second)
	captures := capture.NewService(repo, repo, repo, tx)
	command := capture.Command{
		OwnerID:        owner,
		IdempotencyKey: "new-url",
		SourceType:     domain.SourceURL,
		URL:            "https://example.com/" + uuid.New().String() + "?private=value",
		Keep:           true,
		CorrelationID:  "capture-correlation",
	}
	first, err := captures.Capture(ctx, command)
	if err != nil || first.Outcome != capture.OutcomeCreated {
		t.Fatal("capture failed", err)
	}
	intent, err := repo.GetProcessingIntent(ctx, first.ItemID)
	if err != nil {
		t.Fatal(err)
	}
	var payload []byte
	var eventID uuid.UUID
	var version int64
	if scanErr := pool.QueryRow(
		ctx,
		`SELECT event_id,event_version,payload FROM content.outbox WHERE aggregate_id=$1`,
		first.ItemID,
	).Scan(&eventID, &version, &payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	event, err := events.DecodeProcessingRequested(payload)
	if err != nil ||
		event.EventID != eventID ||
		event.RunID != intent.State().RunID ||
		event.ItemID != first.ItemID ||
		event.Generation != 1 ||
		version != 1 ||
		event.CorrelationID != command.CorrelationID {
		t.Fatal("bad initial event", event, err)
	}
	if eventID == first.ItemID || eventID == event.RunID {
		t.Fatal("event/run/item IDs are conflated")
	}
	command.CorrelationID = "replay-correlation"
	replay, err := captures.Capture(ctx, command)
	if err != nil || replay != first {
		t.Fatal("trace metadata changed replay", err)
	}
	command.IdempotencyKey, command.Later = "reuse", true
	reused, err := captures.Capture(ctx, command)
	if err != nil || reused.ItemID != first.ItemID || reused.Outcome != capture.OutcomeReused {
		t.Fatal("URL not reused", err)
	}
	var count, currentVersion int64
	if scanErr := pool.QueryRow(
		ctx,
		`SELECT (SELECT count(*) FROM content.outbox WHERE aggregate_id=$1),event_version FROM content.items WHERE id=$1`,
		first.ItemID,
	).Scan(&count, &currentVersion); scanErr != nil ||
		count != 1 ||
		currentVersion != 1 {
		t.Fatal("repeat added processing effects", scanErr)
	}
	text, err := captures.Capture(ctx, capture.Command{
		OwnerID:        owner,
		IdempotencyKey: "text",
		SourceType:     domain.SourceText,
		Text:           "raw text",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, intentErr := repo.GetProcessingIntent(ctx, text.ItemID); !errors.Is(intentErr, usecase.ErrProcessingIntentNotFound) {
		t.Fatal("text has processing", intentErr)
	}
	source, err := domain.NewURLSource("https://example.com/legacy/" + uuid.New().String())
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := domain.NewItem(uuid.New(), owner, source, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if created, createErr := repo.Create(ctx, legacy); createErr != nil || !created {
		t.Fatal("legacy seed failed", createErr)
	}
	old, err := captures.Capture(ctx, capture.Command{
		OwnerID:        owner,
		IdempotencyKey: "legacy",
		SourceType:     domain.SourceURL,
		URL:            source.OriginalURL,
	})
	if err != nil || old.ItemID != legacy.ID() || old.Outcome != capture.OutcomeReused {
		t.Fatal("legacy reuse failed", err)
	}
	if _, intentErr := repo.GetProcessingIntent(ctx, legacy.ID()); !errors.Is(intentErr, usecase.ErrProcessingIntentNotFound) {
		t.Fatal("reuse backfilled legacy URL", intentErr)
	}
}

func TestCaptureUsecaseRollsBackProcessingWrites(t *testing.T) {
	for _, step := range []string{"intent", "version", "outbox", "receipt"} {
		t.Run(step, func(t *testing.T) {
			pool, ctx := testPool(t)
			owner := uuid.New()
			cleanupOwner(t, pool, owner)
			tx := postgres.NewTxManager(pool)
			repo := newTestRepository(tx.Executor, 5*time.Second)
			writes := &processingWriteFault{
				Repository: repo,
				step:       step,
			}
			var receipts capture.IdempotencyRepository = repo
			if step == "receipt" {
				receipts = captureReceiptFault{repo}
			}
			captures := capture.NewService(repo, receipts, writes, tx)
			result, err := captures.Capture(ctx, capture.Command{
				OwnerID:        owner,
				IdempotencyKey: "rollback",
				SourceType:     domain.SourceURL,
				URL:            "https://example.com/" + uuid.New().String(),
			})
			if !errors.Is(err, errProcessingUsecaseFailure) || result != (capture.Result{}) {
				t.Fatal("failed capture returned success", result, err)
			}
			var count int
			if scanErr := pool.QueryRow(
				ctx,
				`SELECT (SELECT count(*) FROM content.items WHERE owner_id=$1)+(SELECT count(*) FROM content.idempotency_records WHERE owner_id=$1)+(SELECT count(*) FROM content.item_processing WHERE item_id=$2)+(SELECT count(*) FROM content.outbox WHERE aggregate_id=$2)`,
				owner,
				writes.itemID,
			).Scan(&count); scanErr != nil ||
				count != 0 {
				t.Fatal("partial capture writes survived rollback", count, scanErr)
			}
		})
	}
}

func TestDeleteUsecasePreservesBoundaryAndCleansSnapshot(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	captures := capture.NewService(f.repo, f.repo, f.repo, f.tx)
	if _, stepErr := captures.Capture(ctx, capture.Command{
		OwnerID:        f.item.OwnerID(),
		IdempotencyKey: "legacy",
		SourceType:     domain.SourceURL,
		URL:            f.item.Source().OriginalURL,
	}); stepErr != nil {
		t.Fatal(stepErr)
	}
	intent := processingIntentFixture(t, f.item.ID(), uuid.New(), f.now)
	state := intent.State()
	state.Generation = 7
	intent, err := domain.RestoreProcessingIntent(state)
	if err != nil {
		t.Fatal(err)
	}
	if intentErr := f.repo.CreateProcessingIntent(ctx, intent); intentErr != nil {
		t.Fatal(intentErr)
	}
	snapshot := domain.EnrichmentSnapshot{
		ItemID:      f.item.ID(),
		RunID:       state.RunID,
		Generation:  7,
		ResultID:    uuid.New(),
		Result:      repositoryProcessingResult(),
		ProcessedAt: f.now,
	}
	if snapshotErr := f.repo.SaveEnrichmentSnapshot(ctx, snapshot); snapshotErr != nil {
		t.Fatal(snapshotErr)
	}
	items := itemusecase.NewService(f.repo, f.repo, f.tx)
	command := itemusecase.DeleteCommand{
		OwnerID:       f.item.OwnerID(),
		ItemID:        f.item.ID(),
		CorrelationID: "delete-correlation",
	}
	if deleteErr := items.Delete(ctx, command); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	tombstone, err := f.repo.GetItemTombstone(ctx, f.item.ID())
	if err != nil || tombstone.DeletedGeneration != 8 || tombstone.EventVersion != 1 {
		t.Fatal("wrong deletion receipt", tombstone, err)
	}
	var payload []byte
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT payload FROM content.outbox WHERE aggregate_id=$1`,
		f.item.ID(),
	).Scan(&payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	event, err := events.DecodeItemDeleted(payload)
	if err != nil ||
		event.DeletedGeneration != 8 ||
		event.ItemVersion != tombstone.EventVersion ||
		event.CorrelationID != command.CorrelationID {
		t.Fatal("wrong delete event", event, err)
	}
	if _, intentErr := f.repo.GetProcessingIntent(ctx, f.item.ID()); !errors.Is(intentErr, usecase.ErrProcessingIntentNotFound) {
		t.Fatal("intent survived deletion", intentErr)
	}
	if _, stepErr := items.Get(ctx, f.item.OwnerID(), f.item.ID()); !errors.Is(stepErr, itemusecase.ErrItemNotFound) {
		t.Fatal("Item survived deletion", stepErr)
	}
	var count int
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT (SELECT count(*) FROM content.item_enrichments WHERE item_id=$1)+(SELECT count(*) FROM content.items WHERE id=$1)`,
		f.item.ID(),
	).Scan(&count); scanErr != nil ||
		count != 0 {
		t.Fatal("snapshot survived deletion", scanErr)
	}
	if deleteErr := items.Delete(ctx, command); !errors.Is(deleteErr, itemusecase.ErrItemNotFound) {
		t.Fatal("repeat delete did not return not found", deleteErr)
	}
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
		f.item.ID(),
	).Scan(&count); scanErr != nil ||
		count != 1 {
		t.Fatal("repeat created deletion event", scanErr)
	}
}

func TestDeleteUsecaseRollsBackAtEveryWrite(t *testing.T) {
	for _, step := range []string{"version", "tombstone", "outbox", "delete"} {
		t.Run(step, func(t *testing.T) {
			f, ctx := newProcessingRepositoryFixture(t)
			intent := processingIntentFixture(t, f.item.ID(), uuid.New(), f.now)
			if intentErr := f.repo.CreateProcessingIntent(ctx, intent); intentErr != nil {
				t.Fatal(intentErr)
			}
			snapshot := domain.EnrichmentSnapshot{
				ItemID:      f.item.ID(),
				RunID:       intent.State().RunID,
				Generation:  1,
				ResultID:    uuid.New(),
				Result:      repositoryProcessingResult(),
				ProcessedAt: f.now,
			}
			if snapshotErr := f.repo.SaveEnrichmentSnapshot(ctx, snapshot); snapshotErr != nil {
				t.Fatal(snapshotErr)
			}
			writes := &processingWriteFault{
				Repository: f.repo,
				step:       step,
			}
			var repository itemusecase.Repository = f.repo
			if step == "delete" {
				repository = physicalDeleteFault{f.repo}
			}
			items := itemusecase.NewService(repository, writes, f.tx)
			err := items.Delete(ctx, itemusecase.DeleteCommand{
				OwnerID: f.item.OwnerID(),
				ItemID:  f.item.ID(),
			})
			if !errors.Is(err, errProcessingUsecaseFailure) {
				t.Fatal("fault did not abort delete", err)
			}
			if _, stepErr := f.repo.Get(ctx, f.item.OwnerID(), f.item.ID()); stepErr != nil {
				t.Fatal("Item lost after rollback", stepErr)
			}
			if _, snapshotErr := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID()); snapshotErr != nil {
				t.Fatal("snapshot lost after rollback", snapshotErr)
			}
			if stored, intentErr := f.repo.GetProcessingIntent(ctx, f.item.ID()); intentErr != nil ||
				stored.State().RunID != intent.State().RunID {
				t.Fatal("intent lost after rollback", intentErr)
			}
			var count, version int64
			if scanErr := f.pool.QueryRow(
				ctx,
				`SELECT event_version,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1)+(SELECT count(*) FROM content.item_tombstones WHERE item_id=$1) FROM content.items WHERE id=$1`,
				f.item.ID(),
			).Scan(&version, &count); scanErr != nil ||
				version != 0 ||
				count != 0 {
				t.Fatal("partial delete effects committed", version, count, scanErr)
			}
		})
	}
}

func TestDeleteUsecaseChecksCurrentIntentAfterLockWait(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent := processingIntentFixture(t, f.item.ID(), uuid.New(), f.now)
	if intentErr := f.repo.CreateProcessingIntent(ctx, intent); intentErr != nil {
		t.Fatal(intentErr)
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	first, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	if _, writeErr := first.Exec(ctx, `SELECT id FROM content.items WHERE id=$1 FOR UPDATE`, f.item.ID()); writeErr != nil {
		t.Fatal(writeErr)
	}
	if _, writeErr := first.Exec(
		ctx,
		`UPDATE content.item_processing SET generation=9 WHERE item_id=$1`,
		f.item.ID(),
	); writeErr != nil {
		t.Fatal(writeErr)
	}
	items := itemusecase.NewService(f.repo, f.repo, f.tx)
	done := make(chan error, 1)
	go func() {
		done <- items.Delete(ctx, itemusecase.DeleteCommand{
			OwnerID: f.item.OwnerID(),
			ItemID:  f.item.ID(),
		})
	}()
	testutil.WaitForBlocked(t, f.pool, int32(conn.Conn().PgConn().PID()))
	if commitErr := first.Commit(ctx); commitErr != nil {
		t.Fatal(commitErr)
	}
	if stepErr := <-done; stepErr != nil {
		t.Fatal(stepErr)
	}
	tombstone, err := f.repo.GetItemTombstone(ctx, f.item.ID())
	if err != nil || tombstone.DeletedGeneration != 10 {
		t.Fatal("deletion used stale generation", tombstone, err)
	}
}

func TestDeleteUsecaseRejectsOverflowAndForeignOwner(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent := processingIntentFixture(t, f.item.ID(), uuid.New(), f.now)
	state := intent.State()
	state.Generation = math.MaxInt64
	intent, err := domain.RestoreProcessingIntent(state)
	if err != nil {
		t.Fatal(err)
	}
	if intentErr := f.repo.CreateProcessingIntent(ctx, intent); intentErr != nil {
		t.Fatal(intentErr)
	}
	items := itemusecase.NewService(f.repo, f.repo, f.tx)
	if deleteErr := items.Delete(ctx, itemusecase.DeleteCommand{
		OwnerID: uuid.New(),
		ItemID:  f.item.ID(),
	}); !errors.Is(deleteErr, itemusecase.ErrItemNotFound) {
		t.Fatal("foreign deletion accepted", deleteErr)
	}
	if deleteErr := items.Delete(ctx, itemusecase.DeleteCommand{
		OwnerID: f.item.OwnerID(),
		ItemID:  f.item.ID(),
	}); !errors.Is(deleteErr, domain.ErrProcessingCounterExhausted) {
		t.Fatal("generation overflow accepted", deleteErr)
	}
	var count, version int64
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT event_version,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1)+(SELECT count(*) FROM content.item_tombstones WHERE item_id=$1) FROM content.items WHERE id=$1`,
		f.item.ID(),
	).Scan(&version, &count); scanErr != nil ||
		version != 0 ||
		count != 0 {
		t.Fatal("failed deletion had side effects", scanErr)
	}
}

func processingIntentFixture(
	t *testing.T,
	itemID, runID uuid.UUID,
	now time.Time,
) domain.ProcessingIntent {
	t.Helper()
	intent, err := domain.NewProcessingIntent(itemID, runID, now)
	if err != nil {
		t.Fatal(err)
	}
	return intent
}
