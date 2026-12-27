//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/testutil"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func processingAPIFixture(
	t *testing.T,
) (processingRepositoryFixture, context.Context, *processing.InternalService, domain.ProcessingAttempt) {
	t.Helper()
	f, ctx := newProcessingRepositoryFixture(t)
	intent := processingIntentFixture(t, f.item.ID(), uuid.New(), f.now)
	if err := f.repo.CreateProcessingIntent(ctx, intent); err != nil {
		t.Fatal(err)
	}
	service := processing.NewInternalService(f.repo, f.repo, f.tx)
	attempt := domain.ProcessingAttempt{
		ItemID:     f.item.ID(),
		RunID:      intent.State().RunID,
		Generation: 1,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingDeliver,
	}
	if _, err := service.Begin(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	return f, ctx, service, attempt
}

func processingApplyCommand(attempt domain.ProcessingAttempt) processing.ApplyCommand {
	result := repositoryProcessingResult()
	result.PlainText = "running systems\nкниги\nProcessingTarget\nOriginal accepted body"
	return processing.ApplyCommand{
		Completion: domain.ProcessingCompletion{
			Attempt:    attempt,
			ResultID:   uuid.New(),
			ResultHash: sha256.Sum256([]byte(result.PlainText)),
			Result:     result,
		},
		CorrelationID: "apply-correlation",
	}
}

func TestProcessingAPIApplyReplaySearchRetentionAndDeletion(t *testing.T) {
	f, ctx, service, attempt := processingAPIFixture(t)
	before, err := f.repo.Get(ctx, f.item.OwnerID(), f.item.ID())
	if err != nil {
		t.Fatal(err)
	}
	command := processingApplyCommand(attempt)
	applied, err := service.Apply(ctx, command)
	if err != nil || applied.Decision != domain.ProcessingApplied || applied.SnapshotDecision != domain.SnapshotAccepted {
		t.Fatal(applied, err)
	}
	snapshot, err := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID())
	if err != nil {
		t.Fatal(err)
	}
	old := command
	old.Completion.Attempt.Token = uuid.New()
	old.Completion.Attempt.Number = 5
	replay, err := service.Apply(ctx, old)
	if err != nil || replay.Decision != domain.ProcessingAlreadyApplied {
		t.Fatal("terminal replay depended on attempt", replay, err)
	}
	var version, count int64
	var payload []byte
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT event_version,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1) FROM content.items WHERE id=$1`,
		f.item.ID(),
	).Scan(&version, &count); scanErr != nil ||
		version != 1 ||
		count != 1 {
		t.Fatal("replay had effects", version, count, scanErr)
	}
	if scanErr := f.pool.QueryRow(
		ctx,
		`SELECT payload FROM content.outbox WHERE aggregate_id=$1`,
		f.item.ID(),
	).Scan(&payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	event, err := events.DecodeProcessingCompleted(payload)
	if err != nil ||
		event.CorrelationID != command.CorrelationID ||
		event.RunID != attempt.RunID ||
		event.SnapshotDecision != "accepted" {
		t.Fatal(event, err)
	}
	current := processing.Target{
		ItemID:     f.item.ID(),
		RunID:      attempt.RunID,
		Generation: 1,
	}
	obsolete := current
	obsolete.Generation++
	absent := current
	absent.ItemID = uuid.New()
	states, err := service.States(ctx, []processing.Target{obsolete, current, absent, current})
	if err != nil ||
		len(states) != 4 ||
		states[0].Status != processing.TargetObsolete ||
		states[0].Receipt != nil ||
		states[1].Status != processing.TargetCurrent ||
		states[1].Receipt == nil ||
		states[2].Status != processing.TargetNotFound ||
		states[3].Target != current {
		t.Fatal(states, err)
	}
	assertSearch := func() {
		t.Helper()
		for _, query := range []string{"Заголовок", "Описание", "run system", "книга", "ProcessingTarget"} {
			page, searchErr := f.repo.Search(ctx, search.Params{
				OwnerID: f.item.OwnerID(),
				Query:   query,
				Limit:   10,
			})
			if searchErr != nil || len(page.Items) != 1 || page.Items[0].ID != f.item.ID() {
				t.Fatal("accepted snapshot not searchable", query, page, searchErr)
			}
		}
		for _, query := range []string{"run nonexistent", "кни", "Pr"} {
			page, searchErr := f.repo.Search(ctx, search.Params{
				OwnerID: f.item.OwnerID(),
				Query:   query,
				Limit:   10,
			})
			if searchErr != nil || len(page.Items) != 0 {
				t.Fatal("AND or short-query policy violated", query, page, searchErr)
			}
		}
		page, searchErr := f.repo.Search(ctx, search.Params{
			OwnerID: uuid.New(),
			Query:   "ProcessingTarget",
			Limit:   10,
		})
		if searchErr != nil || len(page.Items) != 0 {
			t.Fatal("foreign search exposed snapshot", page, searchErr)
		}
	}
	assertSearch()
	receipt, err := processing.NewService(f.repo, f.repo, f.tx).Retry(ctx, processing.RetryCommand{
		OwnerID:        f.item.OwnerID(),
		ItemID:         f.item.ID(),
		IdempotencyKey: "retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := service.Apply(ctx, old)
	if err != nil || stale.StaleReason != processing.StaleRun {
		t.Fatal("old terminal run replayed after Retry", stale, err)
	}
	attempt.RunID, attempt.Generation, attempt.Token = receipt.RunID, receipt.Generation, uuid.New()
	if _, err = service.Begin(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	failed := processingApplyCommand(attempt)
	failed.Completion.Result = domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeFailed,
		ErrorCode:        domain.ProcessingErrorFetchTimeout,
		ExtractorVersion: "test-v1",
	}
	retained, err := service.Apply(ctx, failed)
	if err != nil || retained.SnapshotDecision != domain.SnapshotRetained {
		t.Fatal(retained, err)
	}
	afterSnapshot, err := f.repo.GetEnrichmentSnapshot(ctx, f.item.ID())
	if err != nil || !reflect.DeepEqual(snapshot, afterSnapshot) {
		t.Fatal("failed Retry degraded accepted data", afterSnapshot, err)
	}
	after, err := f.repo.Get(ctx, f.item.OwnerID(), f.item.ID())
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("Apply changed Item source or user fields", err)
	}
	assertSearch()
	if deleteErr := itemusecase.NewService(f.repo, f.repo, f.tx).Delete(ctx, itemusecase.DeleteCommand{
		OwnerID: f.item.OwnerID(),
		ItemID:  f.item.ID(),
	}); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	if _, err = service.Apply(ctx, failed); !errors.Is(err, itemusecase.ErrItemNotFound) {
		t.Fatal("late Apply resurrected Item", err)
	}
	states, err = service.States(ctx, []processing.Target{current})
	if err != nil || states[0].Status != processing.TargetNotFound {
		t.Fatal(states, err)
	}
	page, err := f.repo.Search(ctx, search.Params{
		OwnerID: f.item.OwnerID(),
		Query:   "ProcessingTarget",
		Limit:   10,
	})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("deleted enrichment searchable", page, err)
	}
}

func (f *processingWriteFault) SaveEnrichmentSnapshot(
	ctx context.Context,
	snapshot domain.EnrichmentSnapshot,
) error {
	if err := f.Repository.SaveEnrichmentSnapshot(ctx, snapshot); err != nil {
		return err
	}
	if f.step == "snapshot" {
		return errProcessingUsecaseFailure
	}
	return nil
}

func TestApplyRollsBackSnapshotReceiptVersionAndOutbox(t *testing.T) {
	for _, step := range []string{"snapshot", "intent_update", "version", "outbox"} {
		t.Run(step, func(t *testing.T) {
			f, ctx, _, attempt := processingAPIFixture(t)
			before, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
			if err != nil {
				t.Fatal(err)
			}
			faulty := processing.NewInternalService(f.repo, &processingWriteFault{
				Repository: f.repo,
				step:       step,
			}, f.tx)
			command := processingApplyCommand(attempt)
			if _, err = faulty.Apply(ctx, command); !errors.Is(err, errProcessingUsecaseFailure) {
				t.Fatal("injected failure lost", err)
			}
			after, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
			if err != nil || !reflect.DeepEqual(before.State(), after.State()) {
				t.Fatal("terminal receipt partially committed", after.State(), err)
			}
			if _, err = f.repo.GetEnrichmentSnapshot(ctx, f.item.ID()); !errors.Is(err, usecase.ErrEnrichmentSnapshotNotFound) {
				t.Fatal("snapshot escaped rollback", err)
			}
			var effects, version int64
			if scanErr := f.pool.QueryRow(
				ctx,
				`SELECT event_version,(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1) FROM content.items WHERE id=$1`,
				f.item.ID(),
			).Scan(&version, &effects); scanErr != nil ||
				version != 0 ||
				effects != 0 {
				t.Fatal("event escaped rollback", version, effects, scanErr)
			}
			page, err := f.repo.Search(ctx, search.Params{
				OwnerID: f.item.OwnerID(),
				Query:   "ProcessingTarget",
				Limit:   10,
			})
			if err != nil || len(page.Items) != 0 {
				t.Fatal("rolled back snapshot searchable", page, err)
			}
		})
	}
}

func TestConcurrentApplyHasOneTerminalEffect(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "replay", true: "conflict"}[conflict], func(t *testing.T) {
			f, ctx, _, attempt := processingAPIFixture(t)
			command := processingApplyCommand(attempt)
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
			firstDone := make(chan error, 1)
			go func() {
				_, err := processing.NewInternalService(f.repo, f.repo, held).Apply(ctx, command)
				firstDone <- err
			}()
			var pid int32
			select {
			case pid = <-reached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			second := command
			if conflict {
				second.Completion.ResultID = uuid.New()
			}
			type response struct {
				result processing.ApplyResult
				err    error
			}
			secondDone := make(chan response, 1)
			go func() {
				result, err := processing.NewInternalService(f.repo, f.repo, f.tx).Apply(ctx, second)
				secondDone <- response{
					result,
					err,
				}
			}()
			testutil.WaitForBlocked(t, f.pool, pid)
			close(release)
			if err := <-firstDone; err != nil {
				t.Fatal(err)
			}
			got := <-secondDone
			if conflict {
				if !errors.Is(got.err, domain.ErrProcessingResultConflict) {
					t.Fatal("concurrent conflict accepted", got)
				}
			} else if got.err != nil || got.result.Decision != domain.ProcessingAlreadyApplied {
				t.Fatal("concurrent replay failed", got)
			}
			var count int64
			if scanErr := f.pool.QueryRow(
				ctx,
				`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
				f.item.ID(),
			).Scan(&count); scanErr != nil ||
				count != 1 {
				t.Fatal("duplicate Apply effects", count, scanErr)
			}
		})
	}
}

func TestApplyChecksCurrentStateAfterRetryOrDeleteLockWait(t *testing.T) {
	for _, operation := range []string{"retry", "delete"} {
		t.Run(operation, func(t *testing.T) {
			f, ctx, service, attempt := processingAPIFixture(t)
			command := processingApplyCommand(attempt)
			if _, err := service.Apply(ctx, command); err != nil {
				t.Fatal(err)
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
			transition := make(chan error, 1)
			go func() {
				if operation == "delete" {
					transition <- itemusecase.NewService(f.repo, f.repo, held).Delete(ctx, itemusecase.DeleteCommand{
						OwnerID: f.item.OwnerID(),
						ItemID:  f.item.ID(),
					})
					return
				}
				_, err := processing.NewService(f.repo, f.repo, held).Retry(ctx, processing.RetryCommand{
					OwnerID:        f.item.OwnerID(),
					ItemID:         f.item.ID(),
					IdempotencyKey: "retry",
				})
				transition <- err
			}()
			var pid int32
			select {
			case pid = <-reached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			type response struct {
				result processing.ApplyResult
				err    error
			}
			applied := make(chan response, 1)
			go func() {
				result, err := service.Apply(ctx, command)
				applied <- response{
					result,
					err,
				}
			}()
			testutil.WaitForBlocked(t, f.pool, pid)
			close(release)
			if err := <-transition; err != nil {
				t.Fatal(err)
			}
			got := <-applied
			if operation == "delete" {
				if !errors.Is(got.err, itemusecase.ErrItemNotFound) {
					t.Fatal("Apply ignored committed deletion", got)
				}
			} else if got.err != nil || got.result.StaleReason != processing.StaleRun {
				t.Fatal("Apply replayed stale generation", got)
			}
			var count int64
			if scanErr := f.pool.QueryRow(
				ctx,
				`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
				f.item.ID(),
			).Scan(&count); scanErr != nil ||
				count != 2 {
				t.Fatal("stale Apply emitted event", count, scanErr)
			}
		})
	}
}

func TestBeginRollbackKeepsCurrentAttempt(t *testing.T) {
	f, ctx, _, attempt := processingAPIFixture(t)
	before, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if err != nil {
		t.Fatal(err)
	}
	attempt.Number, attempt.Token = 2, uuid.New()
	faulty := processing.NewInternalService(f.repo, &processingWriteFault{
		Repository: f.repo,
		step:       "intent_update",
	}, f.tx)
	if _, err = faulty.Begin(ctx, attempt); !errors.Is(err, errProcessingUsecaseFailure) {
		t.Fatal("injected Begin failure lost", err)
	}
	after, err := f.repo.GetProcessingIntent(ctx, f.item.ID())
	if err != nil || !reflect.DeepEqual(before.State(), after.State()) {
		t.Fatal("failed Begin changed attempt", after.State(), err)
	}
}
