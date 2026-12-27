//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/collection"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func completeReadFixture(
	t *testing.T,
	ctx context.Context,
	f processingRepositoryFixture,
	result domain.ProcessingResult,
	previous *domain.EnrichmentSnapshot,
) *domain.EnrichmentSnapshot {
	t.Helper()
	accepted := previous
	err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		if _, err := f.repo.GetForUpdate(ctx, f.item.OwnerID(), f.item.ID()); err != nil {
			return err
		}
		intent, err := f.repo.GetProcessingIntentForUpdate(ctx, f.item.ID())
		if errors.Is(err, usecase.ErrProcessingIntentNotFound) {
			intent, err = domain.NewProcessingIntent(f.item.ID(), uuid.New(), f.now)
			if err != nil {
				return err
			}
			if err = f.repo.CreateProcessingIntent(ctx, intent); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		state := intent.State()
		attempt := domain.ProcessingAttempt{
			ItemID:     f.item.ID(),
			RunID:      state.RunID,
			Generation: state.Generation,
			Number:     1,
			Token:      uuid.New(),
			Phase:      domain.ProcessingDeliver,
		}
		if _, err = intent.Begin(attempt, f.now); err != nil {
			return err
		}
		completion := domain.ProcessingCompletion{
			Attempt:  attempt,
			ResultID: uuid.New(),
			Result:   result,
		}
		if _, err = intent.ApplyResult(completion, previous, f.now); err != nil {
			return err
		}
		if intent.State().SnapshotDecision == domain.SnapshotAccepted {
			snapshot, snapshotErr := domain.NewEnrichmentSnapshot(
				f.item.ID(),
				state.RunID,
				state.Generation,
				completion.ResultID,
				result,
				f.now,
			)
			if snapshotErr != nil {
				return snapshotErr
			}
			if err = f.repo.SaveEnrichmentSnapshot(ctx, snapshot); err != nil {
				return err
			}
			accepted = &snapshot
		}
		return f.repo.UpdateProcessingIntent(ctx, intent)
	})
	if err != nil {
		t.Fatal(err)
	}
	if accepted != nil {
		stored, readErr := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID())
		if readErr != nil {
			t.Fatal(readErr)
		}
		return &stored
	}
	return nil
}

func TestProcessingReadModelsKeepAcceptedSnapshotAcrossRetry(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	detail, err := f.repo.GetDetail(ctx, f.item.OwnerID(), f.item.ID())
	if err != nil || detail.Processing != nil || detail.Enrichment != nil {
		t.Fatal("legacy URL has processing", detail, err)
	}
	if _, err = f.repo.GetDetail(ctx, uuid.New(), f.item.ID()); !errors.Is(err, itemusecase.ErrItemNotFound) {
		t.Fatal("foreign detail exposed", err)
	}
	if err = f.item.ApplyCapture(true, true, f.now); err != nil {
		t.Fatal(err)
	}
	if err = f.repo.Update(ctx, f.item); err != nil {
		t.Fatal(err)
	}
	snapshot := completeReadFixture(t, ctx, f, repositoryProcessingResult(), nil)
	before, err := f.repo.Get(ctx, f.item.OwnerID(), f.item.ID())
	if err != nil {
		t.Fatal(err)
	}
	retries := processing.NewService(f.repo, f.repo, f.tx)
	command := processing.RetryCommand{
		OwnerID:        f.item.OwnerID(),
		ItemID:         f.item.ID(),
		IdempotencyKey: "retry",
		CorrelationID:  "retry-correlation",
	}
	receipt, err := retries.Retry(ctx, command)
	if err != nil || receipt.Generation != 2 || receipt.Outcome != domain.ProcessingRetryStarted {
		t.Fatal(receipt, err)
	}
	checkReads := func(state domain.ProcessingState) {
		t.Helper()
		detail, readErr := itemusecase.NewService(f.repo, f.repo, f.tx).Get(ctx, command.OwnerID, command.ItemID)
		if readErr != nil || detail.Processing == nil || detail.Enrichment == nil {
			t.Fatal("missing projection", detail, readErr)
		}
		if !reflect.DeepEqual(detail.Item, before) ||
			detail.Processing.State != state ||
			detail.Processing.RunID != receipt.RunID ||
			detail.Processing.Generation != 2 ||
			detail.Enrichment.RunID != snapshot.RunID ||
			detail.Enrichment.Generation != 1 ||
			detail.PlainText != snapshot.Result.PlainText ||
			!reflect.DeepEqual(detail.Enrichment.Metadata, snapshot.Result.Metadata) {
			t.Fatal("current run and accepted origin conflated", detail)
		}
		if state == domain.ProcessingPending &&
			(detail.Processing.Outcome != "" ||
				detail.Processing.ErrorCode != "" ||
				len(detail.Processing.Limitations) != 0) {
			t.Fatal("Retry retained terminal fields", detail.Processing)
		}
		params := collection.ListParams{
			OwnerID: command.OwnerID,
			Limit:   1,
		}
		for _, list := range []func(context.Context, collection.ListParams) (collection.Page, error){
			f.repo.ListRecent,
			f.repo.ListLibrary,
			f.repo.ListLater,
		} {
			page, listErr := list(ctx, params)
			if listErr != nil || len(page.Items) != 1 {
				t.Fatal("list failed", page, listErr)
			}
			card := page.Items[0]
			if card.Processing == nil ||
				card.Enrichment == nil ||
				card.Processing.State != state ||
				card.Processing.Generation != 2 ||
				card.Enrichment.Generation != 1 ||
				card.Enrichment.Metadata.Title != snapshot.Result.Metadata.Title ||
				!card.Enrichment.Coverage.BodyAvailable {
				t.Fatal("list lost accepted snapshot", card)
			}
		}
		page, searchErr := f.repo.Search(ctx, search.Params{
			OwnerID: command.OwnerID,
			Query:   command.ItemID.String(),
			Limit:   1,
		})
		if searchErr != nil || len(page.Items) != 1 || page.Items[0].Processing == nil || page.Items[0].Enrichment == nil {
			t.Fatal("search card lost projection", page, searchErr)
		}
	}
	checkReads(domain.ProcessingPending)
	failed := domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeFailed,
		ErrorCode:        domain.ProcessingErrorFetchTimeout,
		ExtractorVersion: "test-v1",
	}
	completeReadFixture(t, ctx, f, failed, snapshot)
	checkReads(domain.ProcessingFailed)
	replay, err := retries.Retry(ctx, command)
	if err != nil || replay != receipt {
		t.Fatal("terminal replay changed receipt", replay, err)
	}
	if _, err = f.pool.Exec(
		ctx,
		`UPDATE content.processing_retry_receipts SET created_at=now()-INTERVAL '49 hours', expires_at=now()-INTERVAL '25 hours' WHERE owner_id=$1`,
		command.OwnerID,
	); err != nil {
		t.Fatal(err)
	}
	next, err := retries.Retry(ctx, command)
	if err != nil || next.Generation != 3 || next.RunID == receipt.RunID {
		t.Fatal("expired key did not start a new run", next, err)
	}
	if err = itemusecase.NewService(f.repo, f.repo, f.tx).Delete(ctx, itemusecase.DeleteCommand{
		OwnerID: command.OwnerID,
		ItemID:  command.ItemID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = retries.Retry(ctx, command); !errors.Is(err, itemusecase.ErrItemNotFound) {
		t.Fatal("deleted Item replayed receipt", err)
	}
}

func (f *processingWriteFault) UpdateProcessingIntent(
	ctx context.Context,
	intent domain.ProcessingIntent,
) error {
	if err := f.Repository.UpdateProcessingIntent(ctx, intent); err != nil {
		return err
	}
	if f.step == "intent_update" {
		return errProcessingUsecaseFailure
	}
	return nil
}

func (f *processingWriteFault) CompleteProcessingRetry(
	ctx context.Context,
	owner uuid.UUID,
	key string,
	receipt domain.ProcessingRetryReceipt,
) error {
	if err := f.Repository.CompleteProcessingRetry(ctx, owner, key, receipt); err != nil {
		return err
	}
	if f.step == "retry_receipt" {
		return errProcessingUsecaseFailure
	}
	return nil
}

func TestRetryUsecaseRollsBackEveryWrite(t *testing.T) {
	for _, step := range []string{"intent_update", "version", "outbox", "retry_receipt"} {
		t.Run(step, func(t *testing.T) {
			f, ctx := newProcessingRepositoryFixture(t)
			snapshot := completeReadFixture(t, ctx, f, repositoryProcessingResult(), nil)
			before, err := f.repo.GetDetail(ctx, f.item.OwnerID(), f.item.ID())
			if err != nil {
				t.Fatal(err)
			}
			faults := &processingWriteFault{
				Repository: f.repo,
				step:       step,
			}
			service := processing.NewService(f.repo, faults, f.tx)
			command := processing.RetryCommand{
				OwnerID:        f.item.OwnerID(),
				ItemID:         f.item.ID(),
				IdempotencyKey: "rollback",
			}
			if _, err = service.Retry(ctx, command); !errors.Is(err, errProcessingUsecaseFailure) {
				t.Fatal("injected failure lost", err)
			}
			after, err := f.repo.GetDetail(ctx, command.OwnerID, command.ItemID)
			if err != nil || !reflect.DeepEqual(before, after) || after.Enrichment.ResultID != snapshot.ResultID {
				t.Fatal("Retry partially committed", after, err)
			}
			var version, effects int64
			if err = f.pool.QueryRow(
				ctx,
				`SELECT event_version, (SELECT count(*) FROM content.outbox WHERE aggregate_id=$1)+(SELECT count(*) FROM content.processing_retry_receipts WHERE item_id=$1) FROM content.items WHERE id=$1`,
				command.ItemID,
			).Scan(&version, &effects); err != nil ||
				version != 0 ||
				effects != 0 {
				t.Fatal("receipt/event committed without Retry", version, effects, err)
			}
			if _, err = processing.NewService(f.repo, f.repo, f.tx).Retry(ctx, command); err != nil {
				t.Fatal("rolled-back key unusable", err)
			}
		})
	}
}

func TestConcurrentRetriesCreateOneRun(t *testing.T) {
	for _, sameKey := range []bool{true, false} {
		t.Run(fmt.Sprint("same_key=", sameKey), func(t *testing.T) {
			f, ctx := newProcessingRepositoryFixture(t)
			completeReadFixture(t, ctx, f, repositoryProcessingResult(), nil)
			command := processing.RetryCommand{
				OwnerID:        f.item.OwnerID(),
				ItemID:         f.item.ID(),
				IdempotencyKey: "first",
				CorrelationID:  "first-trace",
			}
			reached, release := make(chan int32, 1), make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			held := holdBeforeCommit{
				TxManager: f.tx,
				reached:   reached,
				release:   release,
			}
			type result struct {
				receipt domain.ProcessingRetryReceipt
				err     error
			}
			results := make(chan result, 5)
			go func() {
				r, err := processing.NewService(f.repo, f.repo, held).Retry(ctx, command)
				results <- result{
					r,
					err,
				}
			}()
			var firstPID int32
			select {
			case firstPID = <-reached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			for i := range 4 {
				nextCommand := command
				if !sameKey {
					nextCommand.IdempotencyKey = fmt.Sprintf("other-%d", i)
				}
				go func() {
					r, err := processing.NewService(f.repo, f.repo, f.tx).Retry(ctx, nextCommand)
					results <- result{
						r,
						err,
					}
				}()
			}
			testutil.WaitForBlocked(t, f.pool, firstPID)
			close(release)
			var runID uuid.UUID
			started := 0
			for range 5 {
				got := <-results
				if got.err != nil {
					t.Fatal(got.err)
				}
				if runID == uuid.Nil() {
					runID = got.receipt.RunID
				}
				if got.receipt.RunID != runID || got.receipt.Generation != 2 {
					t.Fatal("concurrent Retry forked run", got.receipt)
				}
				if got.receipt.Outcome == domain.ProcessingRetryStarted {
					started++
				}
			}
			wantStarted := 1
			if sameKey {
				wantStarted = 5
			}
			if started != wantStarted {
				t.Fatal("wrong replay/coalescing outcomes", started)
			}
			var count, version int64
			var payload []byte
			if err := f.pool.QueryRow(
				ctx,
				`SELECT event_version,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1) FROM content.items WHERE id=$1`,
				command.ItemID,
			).Scan(&version, &count); err != nil ||
				version != 1 ||
				count != 1 {
				t.Fatal("duplicate event", version, count, err)
			}
			if err := f.pool.QueryRow(
				ctx,
				`SELECT payload FROM content.outbox WHERE aggregate_id=$1`,
				command.ItemID,
			).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			event, err := events.DecodeProcessingRequested(payload)
			if err != nil || event.RunID != runID || event.CorrelationID != command.CorrelationID {
				t.Fatal("bad Retry handoff", event, err)
			}
		})
	}
}

func TestRetryKeyConflictAndEligibilityDoNotPersistClaims(t *testing.T) {
	f, ctx := newProcessingRepositoryFixture(t)
	service := processing.NewService(f.repo, f.repo, f.tx)
	command := processing.RetryCommand{
		OwnerID:        f.item.OwnerID(),
		ItemID:         f.item.ID(),
		IdempotencyKey: "retry",
	}
	if _, err := service.Retry(ctx, command); !errors.Is(err, processing.ErrNotInitialized) {
		t.Fatal(err)
	}
	result := repositoryProcessingResult()
	result.Limitations = nil
	completeReadFixture(t, ctx, f, result, nil)
	if _, err := service.Retry(ctx, command); !errors.Is(err, processing.ErrRetryNotAllowed) {
		t.Fatal(err)
	}
	var count int64
	if err := f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.processing_retry_receipts WHERE owner_id=$1`,
		command.OwnerID,
	).Scan(&count); err != nil ||
		count != 0 {
		t.Fatal("rejection reserved key", count, err)
	}
	err := f.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		claim := usecase.ProcessingRetryClaim{
			OwnerID:            command.OwnerID,
			ItemID:             uuid.New(),
			Key:                command.IdempotencyKey,
			FingerprintVersion: 1,
			Now:                f.now,
		}
		_, claimed, claimErr := f.repo.ClaimProcessingRetry(ctx, claim)
		if claimErr != nil {
			return fmt.Errorf("claim: %w", claimErr)
		}
		if !claimed {
			return errors.New("Retry fixture key already claimed")
		}
		return f.repo.CompleteProcessingRetry(ctx, command.OwnerID, command.IdempotencyKey, domain.ProcessingRetryReceipt{
			ItemID:             claim.ItemID,
			FingerprintVersion: 1,
			RunID:              uuid.New(),
			Generation:         1,
			Outcome:            domain.ProcessingRetryCoalesced,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Retry(ctx, command); !errors.Is(err, processing.ErrIdempotencyKeyReused) {
		t.Fatal("cross-item key accepted", err)
	}
}
