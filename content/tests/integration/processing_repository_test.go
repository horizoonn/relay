//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase"
)

type processingRepositoryFixture struct {
	pool *pgxpool.Pool
	tx   *postgres.TxManager
	repo *contentpg.Repository
	item domain.Item
	now  time.Time
}

func newProcessingRepositoryFixture(t *testing.T) (processingRepositoryFixture, context.Context) {
	t.Helper()
	pool, ctx := testPool(t)
	manager := postgres.NewTxManager(pool)
	repo := newTestRepository(manager.Executor, 5*time.Second)
	owner, id := uuid.New(), uuid.New()
	now := time.Now().UTC().Truncate(time.Microsecond)
	url := "https://example.com/" + id.String()
	item, err := domain.NewItem(id, owner, domain.Source{
		Type:          domain.SourceURL,
		OriginalURL:   url,
		NormalizedURL: url,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := repo.Create(ctx, item); err != nil || !created {
		t.Fatalf("create fixture Item: %v, %v", created, err)
	}
	cleanupOwner(t, pool, owner)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, query := range []string{
			`DELETE FROM content.outbox WHERE aggregate_id=$1`,
			`DELETE FROM content.processing_retry_receipts WHERE item_id=$1`,
			`DELETE FROM content.item_tombstones WHERE item_id=$1`,
		} {
			if _, err := pool.Exec(cleanupCtx, query, id); err != nil {
				t.Errorf("cleanup Processing records: %v", err)
			}
		}
	})
	return processingRepositoryFixture{
		pool: pool,
		tx:   manager,
		repo: repo,
		item: item,
		now:  now,
	}, ctx
}

func repositoryProcessingResult() domain.ProcessingResult {
	return domain.ProcessingResult{
		Outcome: domain.ProcessingOutcomeReady,
		Metadata: domain.EnrichmentMetadata{
			Title:        "Заголовок",
			Description:  "Описание",
			SiteName:     "Site",
			Author:       "Author",
			ImageURL:     "https://example.com/image",
			FaviconURL:   "https://example.com/icon",
			CanonicalURL: "https://example.com/canonical",
			PublishedAt:  time.Date(2026, 10, 1, 10, 0, 0, 123000, time.FixedZone("east", 3*3600)),
		},
		PlainText: "Body\n\n    preserve code indentation\n",
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		Limitations:      []domain.ProcessingLimitation{domain.LimitationParserError},
		ExtractorVersion: "parser/normalizer-v1",
	}
}

func processingOutboxEvent(
	t *testing.T,
	itemID, runID uuid.UUID,
	generation, version int64,
	now time.Time,
) usecase.OutboxEvent {
	t.Helper()
	event := events.ProcessingRequested{
		EventID:       uuid.New(),
		EventType:     events.ProcessingRequestedType,
		SchemaVersion: 1,
		OccurredAt:    now,
		ItemID:        itemID,
		ItemVersion:   version,
		CorrelationID: "processing-repository-test",
		RunID:         runID,
		Generation:    generation,
		Operation:     "extract_web",
	}
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return usecase.OutboxEvent{
		EventID:      event.EventID,
		EventType:    event.EventType,
		AggregateID:  itemID,
		EventVersion: version,
		Payload:      payload,
		CreatedAt:    now,
	}
}

func TestProcessingRepositoryRoundTripAndRetry(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	itemID, runID := f.item.ID(), uuid.New()
	if _, err := f.repo.GetProcessingIntent(ctx, itemID); !errors.Is(err, usecase.ErrProcessingIntentNotFound) {
		t.Fatalf("absent intent: %v", err)
	}
	if _, err := f.repo.GetEnrichmentSnapshot(ctx, itemID); !errors.Is(err, usecase.ErrEnrichmentSnapshotNotFound) {
		t.Fatalf("absent snapshot: %v", err)
	}
	intent, err := domain.NewProcessingIntent(itemID, runID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if createErr := f.repo.CreateProcessingIntent(ctx, intent); createErr != nil {
		t.Fatal(createErr)
	}
	stored, err := f.repo.GetProcessingIntent(ctx, itemID)
	if err != nil || stored.State().Status != domain.ProcessingPending || stored.State().ResultID != uuid.Nil() {
		t.Fatalf("pending round trip: %v, %v", stored.State(), err)
	}
	attempt := domain.ProcessingAttempt{
		ItemID:     itemID,
		RunID:      runID,
		Generation: 1,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingDeliver,
	}
	completion := domain.ProcessingCompletion{
		Attempt:    attempt,
		ResultID:   uuid.New(),
		ResultHash: sha256.Sum256([]byte("wire Result")),
		Result:     repositoryProcessingResult(),
	}
	var snapshot domain.EnrichmentSnapshot
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), itemID); lockErr != nil {
			return lockErr
		}
		current, loadErr := f.repo.GetProcessingIntentForUpdate(ctx, itemID)
		if loadErr != nil {
			return loadErr
		}
		if _, beginErr := current.Begin(attempt, f.now); beginErr != nil {
			return beginErr
		}
		if _, applyErr := current.ApplyResult(completion, nil, f.now); applyErr != nil {
			return applyErr
		}
		snapshot, loadErr = domain.NewEnrichmentSnapshot(itemID, runID, 1, completion.ResultID, completion.Result, f.now)
		if loadErr != nil {
			return loadErr
		}
		if saveErr := f.repo.SaveEnrichmentSnapshot(ctx, snapshot); saveErr != nil {
			return saveErr
		}
		return f.repo.UpdateProcessingIntent(ctx, current)
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err = f.repo.GetProcessingIntent(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	state := stored.State()
	if state.ResultID != completion.ResultID ||
		state.ResultHash != completion.ResultHash ||
		state.AttemptToken != attempt.Token ||
		!slices.Equal(state.Limitations, completion.Result.Limitations) ||
		state.SnapshotDecision != domain.SnapshotAccepted {
		t.Fatalf("terminal round trip lost receipt: %+v", state)
	}
	accepted, err := f.repo.GetEnrichmentSnapshot(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.Result.Metadata.PublishedAt.Equal(snapshot.Result.Metadata.PublishedAt) {
		t.Fatal("publication instant changed")
	}
	if !accepted.ProcessedAt.Equal(snapshot.ProcessedAt) {
		t.Fatal("snapshot processing instant changed")
	}
	accepted.ProcessedAt = snapshot.ProcessedAt
	accepted.Result.Metadata.PublishedAt = snapshot.Result.Metadata.PublishedAt
	if !reflect.DeepEqual(accepted, snapshot) {
		t.Fatalf("snapshot round trip differs: %+v", accepted)
	}
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), itemID); lockErr != nil {
			return lockErr
		}
		current, loadErr := f.repo.GetProcessingIntentForUpdate(ctx, itemID)
		if loadErr != nil {
			return loadErr
		}
		if _, retryErr := current.Retry(uuid.New(), f.now.Add(time.Minute)); retryErr != nil {
			return retryErr
		}
		return f.repo.UpdateProcessingIntent(ctx, current)
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err = f.repo.GetProcessingIntent(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	state = stored.State()
	if state.Generation != 2 ||
		state.RunID == runID ||
		state.Status != domain.ProcessingPending ||
		state.ResultID != uuid.Nil() ||
		state.ResultHash != ([32]byte{}) ||
		!state.CompletedAt.IsZero() ||
		!state.StartedAt.IsZero() ||
		len(state.Limitations) != 0 {
		t.Fatalf("Retry did not clear execution state: %+v", state)
	}
	accepted, err = f.repo.GetEnrichmentSnapshot(ctx, itemID)
	if err != nil || accepted.Generation != 1 || accepted.RunID != runID || accepted.ResultID != snapshot.ResultID {
		t.Fatalf("Retry replaced accepted origin: %+v, %v", accepted, err)
	}
	bodyOnly := domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeReady,
		PlainText:        "New body",
		Coverage:         domain.EnrichmentCoverage{BodyAvailable: true},
		ExtractorVersion: "v2",
	}
	replacement, err := domain.NewEnrichmentSnapshot(itemID, state.RunID, 2, uuid.New(), bodyOnly, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if saveErr := f.repo.SaveEnrichmentSnapshot(ctx, replacement); saveErr != nil {
		t.Fatal(saveErr)
	}
	accepted, err = f.repo.GetEnrichmentSnapshot(ctx, itemID)
	if err != nil ||
		accepted.Result.Metadata != (domain.EnrichmentMetadata{}) ||
		accepted.Result.PlainText != "New body" ||
		len(accepted.Result.Limitations) != 0 {
		t.Fatalf("snapshot replacement retained obsolete fields: %+v, %v", accepted, err)
	}
}

func TestProcessingRepositoryRollbackAllWrites(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent, err := domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	claim := usecase.ProcessingRetryClaim{
		OwnerID:            f.item.OwnerID(),
		Key:                "rollback",
		ItemID:             f.item.ID(),
		FingerprintVersion: 1,
		Fingerprint:        sha256.Sum256([]byte("retry")),
		Now:                f.now,
	}
	rollbackErr := errors.New("abort transaction after all writes")
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); lockErr != nil {
			return lockErr
		}
		if createErr := f.repo.CreateProcessingIntent(ctx, intent); createErr != nil {
			return createErr
		}
		version, versionErr := f.repo.NextItemEventVersion(ctx, f.item.OwnerID(), f.item.ID())
		if versionErr != nil {
			return versionErr
		}
		if appendErr := f.repo.AppendOutbox(
			ctx,
			processingOutboxEvent(t, f.item.ID(), intent.State().RunID, 1, version, f.now),
		); appendErr != nil {
			return appendErr
		}
		if _, claimed, claimErr := f.repo.ClaimProcessingRetry(ctx, claim); claimErr != nil || !claimed {
			return errors.Join(claimErr, errors.New("claim was not created"))
		}
		receipt := domain.ProcessingRetryReceipt{
			ItemID:             claim.ItemID,
			FingerprintVersion: claim.FingerprintVersion,
			Fingerprint:        claim.Fingerprint,
			RunID:              intent.State().RunID,
			Generation:         1,
			Outcome:            domain.ProcessingRetryCoalesced,
		}
		if completeErr := f.repo.CompleteProcessingRetry(ctx, claim.OwnerID, claim.Key, receipt); completeErr != nil {
			return completeErr
		}
		snapshot, snapshotErr := domain.NewEnrichmentSnapshot(
			f.item.ID(),
			intent.State().RunID,
			1,
			uuid.New(),
			repositoryProcessingResult(),
			f.now,
		)
		if snapshotErr != nil {
			return snapshotErr
		}
		if saveErr := f.repo.SaveEnrichmentSnapshot(ctx, snapshot); saveErr != nil {
			return saveErr
		}
		if tombstoneErr := f.repo.CreateItemTombstone(ctx, usecase.ItemTombstone{
			ItemID:            f.item.ID(),
			DeletedGeneration: 2,
			EventVersion:      version,
			DeletedAt:         f.now,
		}); tombstoneErr != nil {
			return tombstoneErr
		}
		if deleteErr := f.repo.Delete(ctx, f.item.OwnerID(), f.item.ID()); deleteErr != nil {
			return deleteErr
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("rollback error: %v", err)
	}
	var version, intents, snapshots, outbox, receipts, tombstones int64
	const query = `
		SELECT event_version,
			(SELECT count(*) FROM content.item_processing WHERE item_id = $1),
			(SELECT count(*) FROM content.item_enrichments WHERE item_id = $1),
			(SELECT count(*) FROM content.outbox WHERE aggregate_id = $1),
			(SELECT count(*) FROM content.processing_retry_receipts WHERE item_id = $1),
			(SELECT count(*) FROM content.item_tombstones WHERE item_id = $1)
		FROM content.items WHERE id = $1
	`
	if err := f.pool.QueryRow(ctx, query, f.item.ID()).Scan(
		&version,
		&intents,
		&snapshots,
		&outbox,
		&receipts,
		&tombstones,
	); err != nil {
		t.Fatal(err)
	}
	if version+intents+snapshots+outbox+receipts+tombstones != 0 {
		t.Fatalf("rollback left writes: %d %d %d %d %d %d", version, intents, snapshots, outbox, receipts, tombstones)
	}
}

func TestProcessingRepositorySerializesAttempts(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent, err := domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	if createErr := f.repo.CreateProcessingIntent(ctx, intent); createErr != nil {
		t.Fatal(createErr)
	}
	reached, release := make(chan int32, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	held := holdBeforeCommit{
		TxManager: f.tx,
		reached:   reached,
		release:   release,
	}
	begin := func(ctx context.Context, number int64) error {
		if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); lockErr != nil {
			return lockErr
		}
		current, loadErr := f.repo.GetProcessingIntentForUpdate(ctx, f.item.ID())
		if loadErr != nil {
			return loadErr
		}
		attempt := domain.ProcessingAttempt{
			ItemID:     f.item.ID(),
			RunID:      intent.State().RunID,
			Generation: 1,
			Number:     number,
			Token:      uuid.New(),
			Phase:      domain.ProcessingDeliver,
		}
		if _, beginErr := current.Begin(attempt, f.now); beginErr != nil {
			return beginErr
		}
		return f.repo.UpdateProcessingIntent(ctx, current)
	}
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- held.WithinTransaction(ctx, func(ctx context.Context) error { return begin(ctx, 1) })
	}()
	pid := awaitHeldTransaction(t, ctx, reached)
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- f.tx.WithinTransaction(ctx, func(ctx context.Context) error { return begin(ctx, 2) })
	}()
	testutil.WaitForBlocked(t, f.pool, pid)
	unblock()
	if firstErr := <-firstDone; firstErr != nil {
		t.Fatal(firstErr)
	}
	if secondErr := <-secondDone; secondErr != nil {
		t.Fatal(secondErr)
	}
	stored, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if err != nil || stored.State().AttemptNo != 2 {
		t.Fatalf("concurrent attempts lost state: %+v, %v", stored.State(), err)
	}
	late := domain.ProcessingCompletion{
		Attempt: domain.ProcessingAttempt{
			ItemID:     f.item.ID(),
			RunID:      intent.State().RunID,
			Generation: 1,
			Number:     1,
			Token:      uuid.New(),
			Phase:      domain.ProcessingDeliver,
		},
		ResultID: uuid.New(),
		Result:   repositoryProcessingResult(),
	}
	if _, err := stored.ApplyResult(late, nil, f.now); !errors.Is(err, domain.ErrStaleProcessingAttempt) {
		t.Fatalf("late result: %v", err)
	}
}

func TestItemEventVersionOwnerScopeAndOverflow(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	if _, err := f.repo.NextItemEventVersion(ctx, uuid.New(), f.item.ID()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("foreign version update: %v", err)
	}
	for _, want := range []int64{1, 2} {
		if version, err := f.repo.NextItemEventVersion(ctx, f.item.OwnerID(), f.item.ID()); err != nil || version != want {
			t.Fatalf("version=%d want=%d err=%v", version, want, err)
		}
	}
	if _, err := f.pool.Exec(
		ctx,
		`UPDATE content.items SET event_version=$2 WHERE id=$1`,
		f.item.ID(),
		int64(math.MaxInt64),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.NextItemEventVersion(ctx, f.item.OwnerID(), f.item.ID()); !errors.Is(err, domain.ErrProcessingCounterExhausted) {
		t.Fatalf("event counter overflow: %v", err)
	}
}

func TestProcessingFailedIntentRoundTrip(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent, setupErr := domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	attempt := domain.ProcessingAttempt{
		ItemID:     f.item.ID(),
		RunID:      intent.State().RunID,
		Generation: 1,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingDeliver,
	}
	completion := domain.ProcessingCompletion{
		Attempt:    attempt,
		ResultID:   uuid.New(),
		ResultHash: sha256.Sum256([]byte("failed wire Result")),
		Result: domain.ProcessingResult{
			Outcome:          domain.ProcessingOutcomeFailed,
			ErrorCode:        domain.ProcessingErrorFetchTimeout,
			ExtractorVersion: "fetch/v1",
		},
	}
	if transactionErr := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if createErr := f.repo.CreateProcessingIntent(ctx, intent); createErr != nil {
			return createErr
		}
		if _, beginErr := intent.Begin(attempt, f.now); beginErr != nil {
			return beginErr
		}
		if _, applyErr := intent.ApplyResult(completion, nil, f.now); applyErr != nil {
			return applyErr
		}
		return f.repo.UpdateProcessingIntent(ctx, intent)
	}); transactionErr != nil {
		t.Fatal(transactionErr)
	}
	stored, loadErr := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	state := stored.State()
	if state.Status != domain.ProcessingFailed || state.Outcome != domain.ProcessingOutcomeFailed ||
		state.ErrorCode != domain.ProcessingErrorFetchTimeout || state.SnapshotDecision != domain.SnapshotNone ||
		state.ResultID != completion.ResultID || state.ResultHash != completion.ResultHash {
		t.Fatalf("failed round trip lost receipt: %+v", state)
	}
	if _, snapshotErr := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID()); !errors.Is(snapshotErr, usecase.ErrEnrichmentSnapshotNotFound) {
		t.Fatalf("failed run created snapshot: %v", snapshotErr)
	}
}
