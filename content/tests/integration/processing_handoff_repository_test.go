//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func TestProcessingRetryReceiptConcurrencyReplayAndExpiry(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	claim := usecase.ProcessingRetryClaim{
		OwnerID:            f.item.OwnerID(),
		Key:                "retry",
		ItemID:             f.item.ID(),
		FingerprintVersion: 1,
		Fingerprint:        sha256.Sum256([]byte("retry-v1")),
		Now:                f.now,
	}
	receipt := domain.ProcessingRetryReceipt{
		ItemID:             claim.ItemID,
		FingerprintVersion: claim.FingerprintVersion,
		Fingerprint:        claim.Fingerprint,
		RunID:              uuid.New(),
		Generation:         2,
		Outcome:            domain.ProcessingRetryStarted,
	}
	reached, release := make(chan int32, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	held := holdBeforeCommit{
		TxManager: f.tx,
		reached:   reached,
		release:   release,
	}
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- held.WithinTransaction(ctx, func(ctx context.Context) error {
			_, claimed, err := f.repo.ClaimProcessingRetry(ctx, claim)
			if err != nil {
				return err
			}
			if !claimed {
				return errors.New("first Retry did not claim key")
			}
			return f.repo.CompleteProcessingRetry(ctx, claim.OwnerID, claim.Key, receipt)
		})
	}()
	pid := awaitHeldTransaction(t, ctx, reached)
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
			stored, claimed, err := f.repo.ClaimProcessingRetry(ctx, claim)
			if err != nil {
				return err
			}
			if claimed || stored != receipt {
				return errors.New("concurrent Retry did not replay committed receipt")
			}
			return nil
		})
	}()
	testutil.WaitForBlocked(t, f.pool, pid)
	unblock()
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	var status int16
	var expiresAt time.Time
	if err := f.pool.QueryRow(
		ctx,
		`SELECT http_status,expires_at FROM content.processing_retry_receipts WHERE owner_id=$1 AND idempotency_key=$2`,
		claim.OwnerID,
		claim.Key,
	).Scan(&status, &expiresAt); err != nil {
		t.Fatal(err)
	}
	if status != 202 || !expiresAt.Equal(f.now.Add(24*time.Hour)) {
		t.Fatalf("Retry response or TTL changed: status=%d expiry=%s", status, expiresAt)
	}
	changed := claim
	changed.Fingerprint = sha256.Sum256([]byte("different request"))
	changed.Now = expiresAt.Add(-time.Microsecond)
	if err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		stored, claimed, err := f.repo.ClaimProcessingRetry(ctx, changed)
		if err != nil {
			return err
		}
		if claimed || stored != receipt {
			return errors.New("live receipt overwritten by a different request")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changed.Now = expiresAt
	newReceipt := receipt
	newReceipt.Fingerprint = changed.Fingerprint
	newReceipt.RunID = uuid.New()
	newReceipt.Generation = 3
	newReceipt.Outcome = domain.ProcessingRetryCoalesced
	if err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		_, claimed, err := f.repo.ClaimProcessingRetry(ctx, changed)
		if err != nil {
			return err
		}
		if !claimed {
			return errors.New("expired key was not reclaimed")
		}
		if err := f.repo.CompleteProcessingRetry(ctx, changed.OwnerID, changed.Key, receipt); !errors.Is(err, pgx.ErrNoRows) {
			return errors.New("completion accepted old fingerprint")
		}
		return f.repo.CompleteProcessingRetry(ctx, changed.OwnerID, changed.Key, newReceipt)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		stored, claimed, err := f.repo.ClaimProcessingRetry(ctx, changed)
		if err != nil {
			return err
		}
		if claimed || stored != newReceipt {
			return errors.New("expired key retained old response")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(
		ctx,
		`SELECT http_status FROM content.processing_retry_receipts WHERE owner_id=$1 AND idempotency_key=$2`,
		claim.OwnerID,
		claim.Key,
	).Scan(&status); err != nil ||
		status != 200 {
		t.Fatalf("coalesced status=%d err=%v", status, err)
	}
	foreign := claim
	foreign.OwnerID = uuid.New()
	abort := errors.New("rollback foreign claim")
	if err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		_, claimed, err := f.repo.ClaimProcessingRetry(ctx, foreign)
		if err != nil {
			return err
		}
		if !claimed {
			return errors.New("owners shared a Retry key")
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatalf("owner-scoped key: %v", err)
	}
}

func TestOutboxRepositoryDeliveryAndDeleteRetention(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	intent, err := domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	if createErr := f.repo.CreateProcessingIntent(ctx, intent); createErr != nil {
		t.Fatal(createErr)
	}
	first := processingOutboxEvent(t, f.item.ID(), intent.State().RunID, 1, 1, f.now)
	second := processingOutboxEvent(t, f.item.ID(), intent.State().RunID, 1, 2, f.now.Add(time.Second))
	for _, event := range []usecase.OutboxEvent{first, second} {
		if appendErr := f.repo.AppendOutbox(ctx, event); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	pending, err := f.repo.ListPendingOutbox(ctx, f.now, 1)
	if err != nil || len(pending) != 1 || pending[0].EventID != first.EventID {
		t.Fatalf("due batch: %+v, %v", pending, err)
	}
	decoded, err := events.DecodeProcessingRequested(pending[0].Payload)
	if err != nil || decoded.EventID != first.EventID || decoded.ItemVersion != first.EventVersion {
		t.Fatalf("JSONB corrupted event: %+v, %v", decoded, err)
	}
	if retryErr := f.repo.ScheduleOutboxRetry(ctx, first.EventID, f.now.Add(time.Hour)); retryErr != nil {
		t.Fatal(retryErr)
	}
	pending, err = f.repo.ListPendingOutbox(ctx, f.now.Add(time.Second), 10)
	if err != nil || len(pending) != 1 || pending[0].EventID != second.EventID {
		t.Fatalf("backoff batch: %+v, %v", pending, err)
	}
	publishedAt := f.now.Add(2 * time.Second)
	if publishErr := f.repo.MarkOutboxPublished(ctx, second.EventID, publishedAt); publishErr != nil {
		t.Fatal(publishErr)
	}
	if publishErr := f.repo.MarkOutboxPublished(ctx, second.EventID, publishedAt.Add(time.Minute)); publishErr != nil {
		t.Fatal(publishErr)
	}
	var storedPublishedAt time.Time
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT published_at FROM content.outbox WHERE event_id=$1`,
		second.EventID,
	).Scan(&storedPublishedAt); scanErr != nil ||
		!storedPublishedAt.Equal(publishedAt) {
		t.Fatalf("publication replay changed stamp: %s, %v", storedPublishedAt, scanErr)
	}
	if retryErr := f.repo.ScheduleOutboxRetry(ctx, second.EventID, f.now.Add(time.Hour)); !errors.Is(retryErr, pgx.ErrNoRows) {
		t.Fatalf("published event retried: %v", retryErr)
	}
	pending, err = f.repo.ListPendingOutbox(ctx, f.now.Add(time.Hour), 10)
	if err != nil || len(pending) != 1 || pending[0].EventID != first.EventID || pending[0].Attempts != 1 {
		t.Fatalf("due retry: %+v, %v", pending, err)
	}
	if _, listErr := f.repo.ListPendingOutbox(ctx, f.now, 0); listErr == nil {
		t.Fatal("unbounded batch accepted")
	}
	snapshot, err := domain.NewEnrichmentSnapshot(
		f.item.ID(),
		intent.State().RunID,
		1,
		uuid.New(),
		repositoryProcessingResult(),
		f.now,
	)
	if err != nil {
		t.Fatal(err)
	}
	if saveErr := f.repo.SaveEnrichmentSnapshot(ctx, snapshot); saveErr != nil {
		t.Fatal(saveErr)
	}
	tombstone := usecase.ItemTombstone{
		ItemID:            f.item.ID(),
		DeletedGeneration: 2,
		EventVersion:      3,
		DeletedAt:         f.now,
	}
	claim := usecase.ProcessingRetryClaim{
		OwnerID:            f.item.OwnerID(),
		Key:                "retained",
		ItemID:             f.item.ID(),
		FingerprintVersion: 1,
		Now:                f.now,
	}
	err = f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if _, lockErr := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); lockErr != nil {
			return lockErr
		}
		if _, claimed, claimErr := f.repo.ClaimProcessingRetry(ctx, claim); claimErr != nil || !claimed {
			return errors.Join(claimErr, errors.New("failed receipt claim"))
		}
		if completeErr := f.repo.CompleteProcessingRetry(ctx, claim.OwnerID, claim.Key, domain.ProcessingRetryReceipt{
			ItemID:             claim.ItemID,
			FingerprintVersion: claim.FingerprintVersion,
			RunID:              intent.State().RunID,
			Generation:         1,
			Outcome:            domain.ProcessingRetryCoalesced,
		}); completeErr != nil {
			return completeErr
		}
		if tombstoneErr := f.repo.CreateItemTombstone(ctx, tombstone); tombstoneErr != nil {
			return tombstoneErr
		}
		return f.repo.Delete(ctx, f.item.OwnerID(), f.item.ID())
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, getErr := f.repo.GetProcessingIntent(ctx, f.item.ID()); !errors.Is(getErr, usecase.ErrProcessingIntentNotFound) {
		t.Fatalf("intent survived Delete: %v", getErr)
	}
	if _, snapshotErr := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID()); !errors.Is(snapshotErr, usecase.ErrEnrichmentSnapshotNotFound) {
		t.Fatalf("snapshot survived Delete: %v", snapshotErr)
	}
	storedTombstone, err := f.repo.GetItemTombstone(ctx, f.item.ID())
	if err != nil ||
		storedTombstone.ItemID != tombstone.ItemID ||
		storedTombstone.DeletedGeneration != 2 ||
		storedTombstone.EventVersion != 3 ||
		!storedTombstone.DeletedAt.Equal(tombstone.DeletedAt) {
		t.Fatalf("tombstone lost: %+v, %v", storedTombstone, err)
	}
	pending, err = f.repo.ListPendingOutbox(ctx, f.now.Add(time.Hour), 10)
	if err != nil || len(pending) != 1 || pending[0].EventID != first.EventID {
		t.Fatalf("unpublished event lost on Delete: %+v, %v", pending, err)
	}
	if err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		stored, claimed, err := f.repo.ClaimProcessingRetry(ctx, claim)
		if err != nil {
			return err
		}
		if claimed || stored.RunID != intent.State().RunID {
			return errors.New("technical receipt lost on Delete")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
