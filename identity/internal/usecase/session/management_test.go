package session_test

import (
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

func activeSessionForTest(t *testing.T) (domain.User, domain.Session, string) {
	t.Helper()
	now := time.Now().UTC().Add(-time.Minute)
	user, err := domain.NewUser("user@example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	csrf, err := secret.Generate()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := secret.Digest(csrf)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := domain.NewSession(user.ID, hash, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return user, caller, csrf
}

func TestRevokeSession(t *testing.T) {
	t.Parallel()
	user, caller, csrf := activeSessionForTest(t)
	now := caller.CreatedAt
	target := caller
	target.ID = uuid.NewV7()
	storageErr := errors.New("storage unavailable")
	tests := []struct {
		name                             string
		change                           func(*fakeUserRepo, *fakeSessionRepo, *uuid.UUID, *string)
		wantErr                          error
		revoke                           bool
		readUser, readCaller, readTarget bool
	}{
		{
			name:       "other own session",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change:     func(*fakeUserRepo, *fakeSessionRepo, *uuid.UUID, *string) {},
			wantErr:    nil,
			revoke:     true,
		},
		{
			name:       "current session",
			readUser:   true,
			readCaller: true,
			change: func(_ *fakeUserRepo, _ *fakeSessionRepo, id *uuid.UUID, _ *string) {
				*id = caller.ID
			},
			wantErr: nil,
			revoke:  true,
		},
		{
			name:       "already revoked target",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.target.RevokedAt = &now
			},
			wantErr: nil,
			revoke:  false,
		},
		{
			name:       "expired target",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.target.ExpiresAt = now.Add(time.Second)
			},
			wantErr: nil,
			revoke:  false,
		},
		{
			name:       "missing target",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.targetErr = domain.ErrNotFound
			},
			wantErr: session.ErrSessionNotFound,
			revoke:  false,
		},
		{
			name:       "foreign target",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.target.UserID = uuid.NewV7()
			},
			wantErr: session.ErrSessionNotFound,
			revoke:  false,
		},
		{
			name: "empty target ID",
			change: func(_ *fakeUserRepo, _ *fakeSessionRepo, id *uuid.UUID, _ *string) {
				*id = uuid.Nil()
			},
			wantErr: session.ErrInvalidQuery,
			revoke:  false,
		},
		{
			name:       "revoked caller",
			readUser:   true,
			readCaller: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.sess.RevokedAt = &now
			},
			wantErr: session.ErrUnauthenticated,
			revoke:  false,
		},
		{
			name:       "expired caller",
			readUser:   true,
			readCaller: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.sess.ExpiresAt = now.Add(time.Second)
			},
			wantErr: session.ErrUnauthenticated,
			revoke:  false,
		},
		{
			name:     "disabled account",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				u.user.State = domain.UserDisabled
			},
			wantErr: session.ErrUnauthenticated,
			revoke:  false,
		},
		{
			name:       "unknown caller",
			readUser:   true,
			readCaller: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.sessErr = domain.ErrNotFound
			},
			wantErr: session.ErrUnauthenticated,
			revoke:  false,
		},
		{
			name:       "wrong CSRF",
			readUser:   true,
			readCaller: true,
			change: func(_ *fakeUserRepo, _ *fakeSessionRepo, _ *uuid.UUID, raw *string) {
				*raw, _ = secret.Generate()
			},
			wantErr: session.ErrCSRF,
			revoke:  false,
		},
		{
			name: "malformed CSRF",
			change: func(_ *fakeUserRepo, _ *fakeSessionRepo, _ *uuid.UUID, raw *string) {
				*raw = "invalid"
			},
			wantErr: session.ErrCSRF,
			revoke:  false,
		},
		{
			name:     "account storage failure",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				u.err = storageErr
			},
			wantErr: storageErr,
			revoke:  false,
		},
		{
			name:       "target storage failure",
			readUser:   true,
			readCaller: true,
			readTarget: true,
			change: func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) {
				s.targetErr = storageErr
			},
			wantErr: storageErr,
			revoke:  false,
		},
		{
			name:       "revocation storage failure",
			change:     func(_ *fakeUserRepo, s *fakeSessionRepo, _ *uuid.UUID, _ *string) { s.revokeErr = storageErr },
			wantErr:    storageErr,
			revoke:     true,
			readUser:   true,
			readCaller: true,
			readTarget: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
			sessions := &fakeSessionRepo{t: t, sess: caller, target: target, wantUserID: user.ID}
			targetID, rawCSRF := target.ID, csrf
			tt.change(users, sessions, &targetID, &rawCSRF)
			before := time.Now().UTC()
			service, newErr := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
			if newErr != nil {
				t.Fatal(newErr)
			}
			err := service.Revoke(t.Context(), user.ID, caller.ID, targetID, rawCSRF)
			require.ErrorIs(t, err, tt.wantErr)
			wantUserCalls := 0
			if tt.readUser {
				wantUserCalls = 1
			}
			require.Equal(t, wantUserCalls, users.getForUpdateCalls)
			var wantLocks []uuid.UUID
			if tt.readCaller {
				wantLocks = append(wantLocks, caller.ID)
			}
			if tt.readTarget {
				wantLocks = append(wantLocks, targetID)
			}
			require.Equal(t, wantLocks, sessions.getForUpdateIDs)
			if tt.revoke {
				require.Equal(t, []uuid.UUID{targetID}, sessions.revokedIDs)
				require.False(t, sessions.revokedAt[0].Before(before))
				require.False(t, sessions.revokedAt[0].After(time.Now().UTC()))
			} else {
				require.Empty(t, sessions.revokedIDs)
			}
		})
	}
}

func TestListParamsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		params session.ListParams
		valid  bool
	}{
		{name: "minimum", params: session.ListParams{Limit: 1}, valid: true},
		{name: "maximum", params: session.ListParams{Limit: 100}, valid: true},
		{name: "zero", params: session.ListParams{}, valid: false},
		{name: "above maximum", params: session.ListParams{Limit: 101}, valid: false},
		{name: "negative", params: session.ListParams{Limit: -1}, valid: false},
		{name: "empty anchor", params: session.ListParams{Limit: 20, After: &session.Anchor{}}, valid: false},
		{
			name:   "missing anchor ID",
			params: session.ListParams{Limit: 20, After: &session.Anchor{CreatedAt: time.Now()}},
			valid:  false,
		},
		{
			name:   "missing anchor time",
			params: session.ListParams{Limit: 20, After: &session.Anchor{ID: uuid.NewV7()}},
			valid:  false,
		},
		{
			name: "valid anchor",
			params: session.ListParams{
				Limit: 20,
				After: &session.Anchor{CreatedAt: time.Now(), ID: uuid.NewV7()},
			},
			valid: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.params.Validate(); (err == nil) != tt.valid {
				t.Fatalf("Validate() = %v; want valid=%v", err, tt.valid)
			}
		})
	}
}

func TestRevokeAll(t *testing.T) {
	storageErr := errors.New("session revocation failed")
	for _, tt := range []struct {
		name                string
		callerRevoked       bool
		persistErr, wantErr error
	}{
		{name: "success"},
		{name: "storage failure", persistErr: storageErr, wantErr: storageErr},
		{name: "revoked caller", callerRevoked: true, wantErr: session.ErrUnauthenticated},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				user, caller, csrf := activeSessionForTest(t)
				now := time.Now().UTC()
				if tt.callerRevoked {
					caller.RevokedAt = &now
				}
				users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
				sessions := &fakeSessionRepo{t: t, sess: caller, revokeAll: tt.persistErr, wantUserID: user.ID}
				service, err := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
				require.NoError(t, err)
				require.ErrorIs(t, service.RevokeAll(t.Context(), user.ID, caller.ID, csrf), tt.wantErr)
				require.Equal(t, 1, users.getForUpdateCalls)
				require.Equal(t, []uuid.UUID{caller.ID}, sessions.getForUpdateIDs)
				if tt.callerRevoked {
					require.Equal(t, 0, sessions.revokeAllCalls)
				} else {
					require.Equal(t, 1, sessions.revokeAllCalls)
					require.Equal(t, now, sessions.revokeAllAt)
				}
			})
		})
	}
}

func TestListActive(t *testing.T) {
	storageErr := errors.New("session listing failed")
	for _, tt := range []struct {
		name       string
		storageErr error
	}{
		{name: "success"},
		{name: "storage failure", storageErr: storageErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				user, caller, _ := activeSessionForTest(t)
				params := session.ListParams{
					Limit: 2,
					After: &session.Anchor{
						ID:        uuid.NewV7(),
						CreatedAt: caller.CreatedAt,
					},
				}
				page := session.Page{
					Sessions: []session.Info{{
						ID:              caller.ID,
						CreatedAt:       caller.CreatedAt,
						AuthenticatedAt: caller.AuthenticatedAt,
						LastSeenAt:      caller.LastSeenAt,
						ExpiresAt:       caller.ExpiresAt,
					}},
					Next: &session.Anchor{
						ID:        caller.ID,
						CreatedAt: caller.CreatedAt,
					},
				}
				users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
				sessions := &fakeSessionRepo{t: t, sess: caller, page: page, pageErr: tt.storageErr, wantUserID: user.ID}
				service, err := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
				require.NoError(t, err)
				got, err := service.ListActive(t.Context(), user.ID, caller.ID, params)
				require.ErrorIs(t, err, tt.storageErr)
				require.Equal(t, 1, sessions.getCalls)
				require.Equal(t, 1, users.getCalls)
				require.Equal(t, 1, sessions.listActiveCalls)
				require.Equal(t, time.Now().UTC(), sessions.listActiveAt)
				require.Equal(t, params, sessions.listActiveParams)
				if tt.storageErr != nil {
					require.Equal(t, session.Page{}, got)
				} else {
					require.Equal(t, page, got)
				}
			})
		})
	}
}
