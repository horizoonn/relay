//go:build integration

package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"

	identitypg "github.com/horizoonn/relay/identity/internal/repository/postgres"
	sessioncase "github.com/horizoonn/relay/identity/internal/usecase/session"
)

type sessionLockRace struct {
	first, second       *sessioncase.Service
	pool                *pgxpool.Pool
	reached             <-chan struct{}
	heldPID, waitingPID <-chan uint32
	release             func()
}

func newSessionLockRace(t *testing.T, f lifecycleFixture) sessionLockRace {
	t.Helper()
	tx := postgres.NewTxManager(f.pool)
	repo := identitypg.NewRepository(tx.Executor, 15*time.Second)
	reached, release := make(chan struct{}), make(chan struct{})
	heldPID, waitingPID := make(chan uint32, 1), make(chan uint32, 1)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	held := heldTransaction{
		TxManager:  tx,
		reached:    reached,
		backendPID: heldPID,
		release:    release,
	}
	first, err := sessioncase.NewService(repo, repo, held, f.issuer)
	if err != nil {
		t.Fatal(err)
	}
	observer := observingUserRepository{
		Repository: repo,
		executor:   tx.Executor,
		backendPID: waitingPID,
	}
	second, err := sessioncase.NewService(observer, repo, tx, f.issuer)
	if err != nil {
		t.Fatal(err)
	}
	return sessionLockRace{
		first:      first,
		second:     second,
		pool:       f.pool,
		reached:    reached,
		heldPID:    heldPID,
		waitingPID: waitingPID,
		release:    unblock,
	}
}

func (r sessionLockRace) awaitFirst(t *testing.T, ctx context.Context, done <-chan error) {
	t.Helper()
	select {
	case <-r.reached:
	case err := <-done:
		t.Fatalf("first operation returned before the commit barrier: %v", err)
	case <-ctx.Done():
		t.Fatal("first operation did not reach the commit barrier")
	}
}

func (r sessionLockRace) releaseAfterLockWait(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-r.waitingPID:
	case <-ctx.Done():
		t.Fatal("second operation did not attempt the account lock")
	}
	var held uint32
	select {
	case held = <-r.heldPID:
	case <-ctx.Done():
		t.Fatal("first operation did not report its PostgreSQL backend")
	}
	testutil.WaitForBlocked(t, r.pool, int32(held)) //nolint:contextcheck // WaitForBlocked bounds its own query with t.Context()
	r.release()
}
