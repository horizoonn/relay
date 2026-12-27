//go:build integration

package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/password"
	identitypg "github.com/horizoonn/relay/identity/internal/repository/postgres"
	"github.com/horizoonn/relay/identity/internal/secret"
	"github.com/horizoonn/relay/identity/internal/usecase/account"
	"github.com/horizoonn/relay/identity/internal/usecase/email"
)

const replacementPassword = "replacement sufficiently long password"

type resetFixture struct {
	lifecycleFixture
	tx             *postgres.TxManager
	repo           *identitypg.Repository
	user           domain.User
	raw            string
	hashes         [][32]byte
	activeSessions []domain.Session
	oldHash        string
}

func newResetFixture(t *testing.T) (resetFixture, context.Context) {
	t.Helper()
	base, ctx := lifecycle(t)
	f := resetFixture{
		lifecycleFixture: base,
		tx:               postgres.NewTxManager(base.pool),
	}
	f.repo = identitypg.NewRepository(f.tx.Executor, 15*time.Second)
	if _, err := f.pool.Exec(ctx, `UPDATE identity.users SET email_verified_at=NULL WHERE id=$1`, f.current.UserID); err != nil {
		t.Fatal(err)
	}
	var err error
	f.user, err = f.repo.GetUserByID(ctx, f.current.UserID)
	if err != nil {
		t.Fatal(err)
	}
	_, f.oldHash, err = f.repo.GetUserByEmailWithPasswordHash(ctx, f.user.Email)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.activeSessions = []domain.Session{f.current, addSession(t, ctx, base, now, now.Add(time.Hour))}
	for range 2 {
		raw, hash, err := secret.NewPair()
		if err != nil {
			t.Fatal(err)
		}
		token := domain.AccountToken{
			Hash:      hash,
			UserID:    f.user.ID,
			Purpose:   domain.ResetPassword,
			CreatedAt: now,
			ExpiresAt: now.Add(domain.ResetPassword.Lifetime()),
		}
		if err := f.repo.CreateAccountToken(ctx, token); err != nil {
			t.Fatal(err)
		}
		if f.raw == "" {
			f.raw = raw
		}
		f.hashes = append(f.hashes, hash)
	}
	return f, ctx
}

func (f resetFixture) accounts(
	t *testing.T,
	repo account.Repository,
	tx account.Transactor,
	queue email.EmailQueue,
) *account.Service {
	t.Helper()
	cipher, err := email.NewCipher([]byte("reset-test-mail-encryption-key-at-least-32-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	requests, err := email.NewRequests(queue, cipher, unlimitedLimiter{})
	if err != nil {
		t.Fatal(err)
	}
	hasher, err := password.NewHasher(2)
	if err != nil {
		t.Fatal(err)
	}
	service, err := account.NewService(repo, tx, hasher, requests)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestPasswordResetRollback(t *testing.T) {
	for _, tt := range []struct {
		name       string
		queueFails bool
	}{
		{
			name:       "notification insert fails after writing",
			queueFails: true,
		},
		{
			name:       "transaction rejects after callback",
			queueFails: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, ctx := newResetFixture(t)
			failure := errors.New("late reset failure")
			queue := &failedEmailQueue{Repository: f.repo}
			cleanupResetNotification(t, f, queue)
			var tx account.Transactor = f.tx
			if tt.queueFails {
				queue.err = failure
			} else {
				tx = abortAfterCallback{
					TxManager: f.tx,
					err:       failure,
				}
			}
			service := f.accounts(t, f.repo, tx, queue)
			if err := service.ResetPassword(ctx, f.raw, replacementPassword); !errors.Is(err, failure) {
				t.Fatalf("reset error=%v; want late failure", err)
			}
			user, hash, err := f.repo.GetUserByEmailWithPasswordHash(ctx, f.user.Email)
			if err != nil {
				t.Fatal(err)
			}
			if hash != f.oldHash {
				t.Fatal("rolled-back reset changed password")
			}
			if user.EmailVerifiedAt != nil {
				t.Fatal("rolled-back reset verified email")
			}
			if !user.UpdatedAt.Equal(f.user.UpdatedAt) {
				t.Fatal("rolled-back reset changed user timestamp")
			}
			for _, session := range f.activeSessions {
				stored, err := f.repo.GetSession(ctx, f.user.ID, session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if stored.RevokedAt != nil {
					t.Fatalf("rolled-back reset revoked session %s", session.ID)
				}
			}
			for _, hash := range f.hashes {
				token, err := f.repo.GetAccountToken(ctx, hash)
				if err != nil {
					t.Fatal(err)
				}
				if token.UsedAt != nil {
					t.Fatal("rolled-back reset consumed an account token")
				}
			}
			var jobs int
			if queue.id == uuid.Nil() {
				t.Fatal("failure did not reach notification insertion")
			}
			if err := f.pool.QueryRow(
				ctx,
				`SELECT count(*) FROM identity.email_jobs WHERE id=$1`,
				queue.id,
			).Scan(&jobs); err != nil {
				t.Fatal(err)
			}
			if jobs != 0 {
				t.Fatal("rolled-back reset persisted notification")
			}
			queue.err = nil
			retry := f.accounts(t, f.repo, f.tx, queue)
			if err := retry.ResetPassword(ctx, f.raw, replacementPassword); err != nil {
				t.Fatalf("token is not reusable after rollback: %v", err)
			}
		})
	}
}

func TestConcurrentPasswordReset(t *testing.T) {
	f, ctx := newResetFixture(t)
	reached, release := make(chan struct{}), make(chan struct{})
	heldPID, waitingPID := make(chan uint32, 1), make(chan uint32, 1)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	held := heldTransaction{
		TxManager:  f.tx,
		reached:    reached,
		backendPID: heldPID,
		release:    release,
	}
	firstQueue := &failedEmailQueue{Repository: f.repo}
	cleanupResetNotification(t, f, firstQueue)
	first := f.accounts(t, f.repo, held, firstQueue)
	observer := observingUserRepository{
		Repository: f.repo,
		executor:   f.tx.Executor,
		backendPID: waitingPID,
	}
	second := f.accounts(t, observer, f.tx, f.repo)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first.ResetPassword(ctx, f.raw, replacementPassword) }()
	select {
	case <-reached:
	case err := <-firstDone:
		t.Fatalf("first reset failed before commit barrier: %v", err)
	case <-ctx.Done():
		t.Fatal("first reset did not reach commit barrier")
	}
	go func() { secondDone <- second.ResetPassword(ctx, f.raw, replacementPassword) }()
	select {
	case <-waitingPID:
	case <-ctx.Done():
		t.Fatal("second reset did not attempt account lock")
	}
	testutil.WaitForBlocked(t, f.pool, int32(<-heldPID))
	unblock()
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; !errors.Is(err, account.ErrInvalidToken) {
		t.Fatalf("second reset error=%v; want ErrInvalidToken", err)
	}
	_, hash, err := f.repo.GetUserByEmailWithPasswordHash(ctx, f.user.Email)
	if err != nil {
		t.Fatal(err)
	}
	matched, err := password.Verify(replacementPassword, hash)
	if err != nil || !matched {
		t.Fatalf("successful reset did not save replacement password: matched=%v err=%v", matched, err)
	}
	for _, hash := range f.hashes {
		token, err := f.repo.GetAccountToken(ctx, hash)
		if err != nil {
			t.Fatal(err)
		}
		if token.UsedAt == nil {
			t.Fatal("successful reset left a reset token active")
		}
	}
	for _, session := range f.activeSessions {
		stored, err := f.repo.GetSession(ctx, f.user.ID, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.RevokedAt == nil {
			t.Fatal("successful reset left a session active")
		}
	}
}

func cleanupResetNotification(t *testing.T, f resetFixture, queue *failedEmailQueue) {
	t.Helper()
	t.Cleanup(func() {
		if queue.id == uuid.Nil() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.pool.Exec(ctx, `DELETE FROM identity.email_jobs WHERE id=$1`, queue.id); err != nil {
			t.Errorf("clean up reset notification: %v", err)
		}
	})
}
