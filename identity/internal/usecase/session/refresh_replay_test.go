package session_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/secret"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

type replayTransaction struct{ committed bool }

func (tx *replayTransaction) WithinTransaction(
	ctx context.Context,
	fn func(context.Context) error,
) error {
	if err := fn(ctx); err != nil {
		return err
	}
	tx.committed = true
	return nil
}

func TestRefreshReplayCommitsRevocationBeforeAuthenticationError(t *testing.T) {
	t.Parallel()
	storageErr := errors.New("revocation failed")
	for _, tc := range []struct {
		name      string
		age       time.Duration
		revokeErr error
		wantErr   error
		commit    bool
	}{
		{
			name:      "boundary conflict",
			age:       domain.RefreshReuseWindow,
			revokeErr: nil,
			wantErr:   session.ErrRefreshConflict,
			commit:    false,
		},
		{
			name:      "late replay",
			age:       domain.RefreshReuseWindow + time.Microsecond,
			revokeErr: nil,
			wantErr:   session.ErrUnauthenticated,
			commit:    true,
		},
		{
			name:      "failed revoke",
			age:       time.Minute / 2,
			revokeErr: storageErr,
			wantErr:   storageErr,
			commit:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				user, current, csrf := activeSessionForTest(t)
				raw, err := secret.Generate()
				if err != nil {
					t.Fatal(err)
				}
				hash, err := secret.Digest(raw)
				if err != nil {
					t.Fatal(err)
				}
				used := time.Now().UTC().Add(-tc.age)
				credential := domain.RefreshCredential{
					TokenHash: hash,
					SessionID: current.ID,
					CreatedAt: current.CreatedAt,
					ExpiresAt: current.ExpiresAt,
					UsedAt:    &used,
				}
				users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
				sessions := &fakeSessionRepo{
					t:          t,
					sess:       current,
					cred:       credential,
					revokeErr:  tc.revokeErr,
					wantUserID: user.ID,
					wantHash:   hash,
				}
				tx := &replayTransaction{}
				service, err := session.NewService(users, sessions, tx, unusedIssuer{})
				if err != nil {
					t.Fatal(err)
				}
				_, err = service.Refresh(t.Context(), raw, csrf)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Refresh() error = %v, want %v", err, tc.wantErr)
				}
				if tx.committed != tc.commit {
					t.Fatalf("committed = %v, want %v", tx.committed, tc.commit)
				}
				if users.getForUpdateCalls != 1 {
					t.Fatalf("getForUpdateCalls = %d, want 1", users.getForUpdateCalls)
				}
				if tc.age > domain.RefreshReuseWindow {
					if !slices.Equal(sessions.revokedIDs, []uuid.UUID{current.ID}) {
						t.Fatalf("revokedIDs = %v, want [%s]", sessions.revokedIDs, current.ID)
					}
				} else if len(sessions.revokedIDs) != 0 {
					t.Fatalf("revokedIDs = %v, want empty", sessions.revokedIDs)
				}
			})
		})
	}
}
