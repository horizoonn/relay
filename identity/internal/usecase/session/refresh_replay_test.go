package session_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"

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
			synctest.Test(t, func(t *testing.T) {
				user, current, csrf := activeSessionForTest(t)
				raw, err := secret.Generate()
				require.NoError(t, err)
				hash, err := secret.Digest(raw)
				require.NoError(t, err)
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
				require.NoError(t, err)
				_, err = service.Refresh(t.Context(), raw, csrf)
				require.ErrorIs(t, err, tc.wantErr)
				require.Equal(t, tc.commit, tx.committed)
				require.Equal(t, 1, users.getForUpdateCalls)
				if tc.age > domain.RefreshReuseWindow {
					require.Equal(t, []uuid.UUID{current.ID}, sessions.revokedIDs)
				} else {
					require.Empty(t, sessions.revokedIDs)
				}
			})
		})
	}
}
