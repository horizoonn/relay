package reconciliation

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type scanFixture struct {
	pages             []domain.RunScanPage
	through           []time.Time
	after             []*domain.RunScanCursor
	tx                Transaction
	transactions      int
	transactionErrors map[int]error
}

func (f *scanFixture) ScanUnfinishedRuns(
	_ context.Context,
	params domain.RunScanParams,
) (domain.RunScanPage, error) {
	f.through = append(f.through, params.CreatedThrough)
	f.after = append(f.after, params.After)
	page := f.pages[0]
	f.pages = f.pages[1:]
	return page, nil
}

func (f *scanFixture) WithinTransaction(
	ctx context.Context,
	fn func(context.Context, Transaction) error,
) error {
	f.transactions++
	if err := f.transactionErrors[f.transactions]; err != nil {
		return err
	}
	return fn(ctx, f.tx)
}

type observationTransaction struct {
	Transaction
	runs      map[uuid.UUID]domain.Run
	cancelled int
}

func (tx *observationTransaction) LockRun(_ context.Context, id uuid.UUID) (domain.Run, error) {
	return tx.runs[id], nil
}

func (tx *observationTransaction) CancelRun(_ context.Context, id uuid.UUID, _ time.Time) (bool, error) {
	run := tx.runs[id]
	changed, err := run.Cancel(run.CreatedAt())
	if err != nil {
		return false, err
	}
	tx.runs[id] = run
	tx.cancelled++
	return changed, nil
}

type statesFunc func([]domain.Target) ([]State, error)

func (f statesFunc) States(_ context.Context, targets []domain.Target) ([]State, error) {
	return f(targets)
}

func candidate(t *testing.T, now time.Time) (domain.RunScanCandidate, domain.Run) {
	t.Helper()
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	return domain.RunScanCandidate{
		Target:    run.Target(),
		State:     run.State(),
		CreatedAt: now,
	}, run
}

func TestWholeBatchIsValidatedBeforeAnyMutation(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	first, run := candidate(t, now.Add(-3*time.Minute))
	second, _ := candidate(t, now.Add(-3*time.Minute))
	store := &scanFixture{
		pages: []domain.RunScanPage{{Runs: []domain.RunScanCandidate{first, second}}},
		tx:    &observationTransaction{runs: map[uuid.UUID]domain.Run{run.ID(): run}},
	}
	content := statesFunc(func(targets []domain.Target) ([]State, error) {
		return []State{
			{Target: targets[0], Status: Obsolete},
			{Target: targets[0], Status: Current},
		}, nil
	})
	if _, err := NewService(store, content, zap.NewNop()).Pass(t.Context(), now); !errors.Is(err, ErrInvalidStates) || store.transactions != 0 {
		t.Fatal("a valid prefix mutated before invalid batch suffix", err, store.transactions)
	}
}

func TestPassKeepsBoundaryAcrossPagesAndCancelsEachTarget(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	first, one := candidate(t, now.Add(-3*time.Minute))
	second, two := candidate(t, now.Add(-3*time.Minute))
	cursor := &domain.RunScanCursor{
		CreatedAt: first.CreatedAt,
		RunID:     first.RunID,
	}
	tx := &observationTransaction{runs: map[uuid.UUID]domain.Run{one.ID(): one, two.ID(): two}}
	store := &scanFixture{
		pages: []domain.RunScanPage{
			{Runs: []domain.RunScanCandidate{first}, Next: cursor},
			{Runs: []domain.RunScanCandidate{second}},
		},
		tx: tx,
	}
	content := statesFunc(func(targets []domain.Target) ([]State, error) {
		return []State{{Target: targets[0], Status: NotFound}}, nil
	})
	stats, err := NewService(store, content, zap.NewNop()).Pass(t.Context(), now)
	if err != nil ||
		stats.Cancelled != 2 ||
		tx.cancelled != 2 ||
		len(store.through) != 2 ||
		store.through[0] != now.Add(-MinimumAge) ||
		store.through[0] != store.through[1] ||
		store.after[0] != nil ||
		store.after[1] != cursor {
		t.Fatal("pass changed its discovery boundary or skipped a target", stats, err)
	}
}

func TestLocalRunErrorDoesNotStarveLaterTargets(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	first, one := candidate(t, now.Add(-4*time.Minute))
	second, two := candidate(t, now.Add(-3*time.Minute))
	tx := &observationTransaction{runs: map[uuid.UUID]domain.Run{one.ID(): one, two.ID(): two}}
	store := &scanFixture{
		pages:             []domain.RunScanPage{{Runs: []domain.RunScanCandidate{first, second}}},
		tx:                tx,
		transactionErrors: map[int]error{1: domain.ErrCorruptResult},
	}
	content := statesFunc(func(targets []domain.Target) ([]State, error) {
		states := make([]State, len(targets))
		for i, target := range targets {
			states[i] = State{Target: target, Status: Obsolete}
		}
		return states, nil
	})
	stats, err := NewService(store, content, zap.NewNop()).Pass(t.Context(), now)
	if !errors.Is(err, domain.ErrCorruptResult) ||
		stats.Scanned != 2 ||
		stats.Cancelled != 1 ||
		stats.Failures != 1 ||
		tx.cancelled != 1 {
		t.Fatal(stats, err)
	}
}

func TestPassStopsOnUnknownTransactionFailure(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	first, _ := candidate(t, now.Add(-3*time.Minute))
	second, _ := candidate(t, now.Add(-3*time.Minute))
	failure := errors.New("database unavailable")
	store := &scanFixture{
		pages:             []domain.RunScanPage{{Runs: []domain.RunScanCandidate{first, second}}},
		transactionErrors: map[int]error{1: failure},
	}
	content := statesFunc(func(targets []domain.Target) ([]State, error) {
		return []State{
			{Target: targets[0], Status: Obsolete},
			{Target: targets[1], Status: Obsolete},
		}, nil
	})
	stats, err := NewService(store, content, zap.NewNop()).Pass(t.Context(), now)
	if !errors.Is(err, failure) || stats.Scanned != 1 || store.transactions != 1 {
		t.Fatal(stats, err)
	}
}
