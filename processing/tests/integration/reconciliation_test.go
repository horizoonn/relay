//go:build integration

package integration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/usecase/reconciliation"
)

type authoritativeStates struct {
	byRun   map[uuid.UUID]reconciliation.Status
	status  reconciliation.Status
	receipt *domain.Receipt
	err     error
}

func (c authoritativeStates) States(
	_ context.Context,
	targets []domain.Target,
) ([]reconciliation.State, error) {
	if c.err != nil {
		return nil, c.err
	}
	states := make([]reconciliation.State, len(targets))
	for i, t := range targets {
		status := c.status
		if override, ok := c.byRun[t.RunID]; ok {
			status = override
		}
		states[i] = reconciliation.State{
			Target:  t,
			Status:  status,
			Receipt: c.receipt,
		}
	}
	return states, nil
}

func reconcileService(repo *postgres.Repository, content authoritativeStates) *reconciliation.Service {
	store := postgres.NewTxStore(repo, func(tx *postgres.Tx) reconciliation.Transaction { return tx })
	return reconciliation.NewService(store, content, zap.NewNop())
}

func reconciliationNow() time.Time { return time.Now().UTC().Add(3 * time.Minute) }

func TestReconcilerRepairsTerminalExtractWithoutDuplicateJobs(t *testing.T) {
	for _, state := range []string{"missing", "completed", "cancelled", "discarded"} {
		t.Run(state, func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			replacementNativeState(t, pool, execution.JobID, state)
			service := reconcileService(repo, authoritativeStates{status: reconciliation.Current})
			now := reconciliationNow()
			stats, err := service.Pass(t.Context(), now)
			if err != nil || stats.Replaced != 1 {
				t.Fatal(stats, err)
			}
			current := replacementRun(t, repo, run.ID())
			if current.ExtractJobID() == execution.JobID ||
				current.ExtractJobID() == 0 ||
				current.FetchAttempts() != 0 ||
				current.LastAttemptNumber() != 0 {
				t.Fatal("replacement changed dispatch/attempt counters", current)
			}
			stats, err = service.Pass(t.Context(), now)
			if err != nil || stats.Replaced != 0 {
				t.Fatal("runnable replacement was replaced again", stats, err)
			}
			var active int
			if err = pool.QueryRow(
				t.Context(),
				`SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$1 AND state='available'`,
				run.ID().String(),
			).Scan(&active); err != nil ||
				active != 1 {
				t.Fatal(active, err)
			}
		})
	}
}

func TestReconcilerLeavesNativeRunningAndContentOutageUntouched(t *testing.T) {
	_, repo, _, run, _ := runningFixture(t)
	before := replacementRun(t, repo, run.ID())
	stats, err := reconcileService(
		repo,
		authoritativeStates{status: reconciliation.Current},
	).Pass(t.Context(), reconciliationNow())
	if err != nil || stats.Replaced != 0 || replacementRun(t, repo, run.ID()) != before {
		t.Fatal("native running execution was mutated", stats, err)
	}
	unavailable := errors.New("authoritative fixture unavailable")
	if _, err = reconcileService(repo, authoritativeStates{err: unavailable}).Pass(t.Context(), reconciliationNow()); !errors.Is(err, unavailable) ||
		replacementRun(t, repo, run.ID()) != before {
		t.Fatal("Content outage mutated run", err)
	}
}

func TestReconcilerRecoversExhaustedFetchToImmutableDelivery(t *testing.T) {
	pool, repo, run, old := exhaustedFixture(t, "missing")
	stats, err := reconcileService(
		repo,
		authoritativeStates{status: reconciliation.Current},
	).Pass(t.Context(), reconciliationNow())
	if err != nil || stats.Replaced != 1 {
		t.Fatal(stats, err)
	}
	current := replacementRun(t, repo, run.ID())
	if current.State() != domain.RunResultPending ||
		current.ResultOutcome() != domain.OutcomeFailed ||
		current.FetchAttempts() != 3 ||
		current.LastAttemptNumber() != old.Number ||
		current.DeliveryJobID() == 0 {
		t.Fatal("exhausted recovery lost immutable handoff", current)
	}
	var code string
	if err = pool.QueryRow(
		t.Context(),
		`SELECT state FROM processing.river_job WHERE id=$1`,
		current.DeliveryJobID(),
	).Scan(&code); err != nil ||
		code != "available" {
		t.Fatal(code, err)
	}
}

func TestReconcilerReplacesDeliveryAndImportsTerminalReceipt(t *testing.T) {
	pool, repo, run, old, stored := deliveryFixture(t)
	before := replacementRun(t, repo, run.ID())
	replacementNativeState(t, pool, old.Execution.JobID, "missing")
	service := reconcileService(repo, authoritativeStates{status: reconciliation.Current})
	stats, err := service.Pass(t.Context(), reconciliationNow())
	if err != nil || stats.Replaced != 1 {
		t.Fatal(stats, err)
	}
	current := replacementRun(t, repo, run.ID())
	if current.DeliveryJobID() == old.Execution.JobID ||
		current.ResultID() != stored.ID ||
		current.ResultHash() != stored.Hash ||
		current.FetchAttempts() != before.FetchAttempts() ||
		current.DeliveryAttempts() != before.DeliveryAttempts() ||
		current.LastAttemptNumber() != before.LastAttemptNumber() {
		t.Fatal("delivery repair changed saved extraction", current)
	}
	receipt := &domain.Receipt{
		ID:      stored.ID,
		Hash:    stored.Hash,
		Outcome: stored.Result.Outcome,
	}
	stats, err = reconcileService(repo, authoritativeStates{
		status:  reconciliation.Current,
		receipt: receipt,
	}).Pass(t.Context(), reconciliationNow())
	if err != nil || stats.Completed != 1 {
		t.Fatal(stats, err)
	}
	current = replacementRun(t, repo, run.ID())
	var payloads, queued int
	err = pool.QueryRow(
		t.Context(),
		`SELECT (SELECT count(*) FROM processing.results WHERE run_id=$1),(SELECT count(*) FROM processing.river_job WHERE args->>'run_id'=$2 AND state IN ('available','scheduled','retryable','pending'))`,
		run.ID(),
		run.ID().String(),
	).Scan(&payloads, &queued)
	if err != nil || current.State() != domain.RunCompleted || current.ResultID() != stored.ID || payloads != 0 || queued != 0 {
		t.Fatal("terminal receipt did not atomically clean payload/cancel queued work", err, payloads, queued)
	}
}

func TestReconcilerImportsReceiptWithoutLocalResult(t *testing.T) {
	_, repo, _, run, _ := runningFixture(t)
	receipt := &domain.Receipt{
		ID:      uuid.New(),
		Hash:    [32]byte{1},
		Outcome: domain.OutcomeReady,
	}
	stats, err := reconcileService(repo, authoritativeStates{
		status:  reconciliation.Current,
		receipt: receipt,
	}).Pass(t.Context(), reconciliationNow())
	current := replacementRun(t, repo, run.ID())
	if err != nil ||
		stats.Completed != 1 ||
		current.State() != domain.RunCompleted ||
		current.ResultID() != receipt.ID ||
		current.FetchAttempts() != 0 {
		t.Fatal("restored terminal receipt dispatched extraction", stats, err)
	}
}

func TestConcurrentReconcilerPassesProduceOneReplacement(t *testing.T) {
	pool, repo, _, run, execution := runningFixture(t)
	replacementNativeState(t, pool, execution.JobID, "completed")
	service := reconcileService(repo, authoritativeStates{status: reconciliation.Current})
	var wg sync.WaitGroup
	var replaced atomic.Int32
	failures := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			stats, err := service.Pass(t.Context(), reconciliationNow())
			replaced.Add(int32(stats.Replaced))
			failures <- err
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if replaced.Load() != 1 {
		t.Fatal("concurrent passes replaced runnable current job", replaced.Load(), run.ID())
	}
}

var errReconciliationFixture = errors.New("reconciliation rollback fixture")

type (
	cleanupFaultStore       struct{ base reconciliation.Store }
	cleanupFaultTransaction struct{ reconciliation.Transaction }
)

func (s cleanupFaultStore) ScanUnfinishedRuns(
	ctx context.Context,
	params domain.RunScanParams,
) (domain.RunScanPage, error) {
	return s.base.ScanUnfinishedRuns(ctx, params)
}

func (s cleanupFaultStore) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, reconciliation.Transaction) error,
) error {
	return s.base.WithinTransaction(ctx, func(ctx context.Context, tx reconciliation.Transaction) error {
		return fn(ctx, cleanupFaultTransaction{Transaction: tx})
	})
}

func (tx cleanupFaultTransaction) CancelRun(
	ctx context.Context,
	id uuid.UUID,
	now time.Time,
) (bool, error) {
	if _, err := tx.Transaction.CancelRun(ctx, id, now); err != nil {
		return false, err
	}
	return false, errReconciliationFixture
}

func (tx cleanupFaultTransaction) CompleteReconciled(
	ctx context.Context,
	id uuid.UUID,
	receipt domain.Receipt,
	now time.Time,
) error {
	if err := tx.Transaction.CompleteReconciled(ctx, id, receipt, now); err != nil {
		return err
	}
	return errReconciliationFixture
}

func TestAuthoritativeCleanupFailureRollsBackCleanly(t *testing.T) {
	for _, status := range []reconciliation.Status{reconciliation.Obsolete, reconciliation.Current} {
		t.Run(string(status), func(t *testing.T) {
			pool, repo, _, run, execution := runningFixture(t)
			before := replacementRun(t, repo, run.ID())
			content := authoritativeStates{status: status}
			if status == reconciliation.Current {
				content.receipt = &domain.Receipt{
					ID:      uuid.New(),
					Hash:    [32]byte{1},
					Outcome: domain.OutcomeReady,
				}
			}
			store := cleanupFaultStore{
				base: postgres.NewTxStore(repo, func(tx *postgres.Tx) reconciliation.Transaction { return tx }),
			}
			stats, err := reconciliation.NewService(store, content, zap.NewNop()).Pass(t.Context(), reconciliationNow())
			if !errors.Is(err, errReconciliationFixture) ||
				stats.Failures != 1 ||
				replacementRun(t, repo, run.ID()) != before {
				t.Fatal("cleanup error hidden or mutation survived rollback", stats, err)
			}
			var requested bool
			if err := pool.QueryRow(
				t.Context(),
				`SELECT metadata ? 'cancel_attempted_at' FROM processing.river_job WHERE id=$1`,
				execution.JobID,
			).Scan(&requested); err != nil ||
				requested {
				t.Fatal("failed cleanup cancelled native execution", requested, err)
			}
		})
	}
}
