package session_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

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
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Revoke() error = %v, want %v", err, tt.wantErr)
			}
			wantUserCalls := 0
			if tt.readUser {
				wantUserCalls = 1
			}
			if users.getForUpdateCalls != wantUserCalls {
				t.Fatalf("getForUpdateCalls = %d, want %d", users.getForUpdateCalls, wantUserCalls)
			}
			var wantLocks []uuid.UUID
			if tt.readCaller {
				wantLocks = append(wantLocks, caller.ID)
			}
			if tt.readTarget {
				wantLocks = append(wantLocks, targetID)
			}
			if !slices.Equal(sessions.getForUpdateIDs, wantLocks) {
				t.Fatalf("getForUpdateIDs = %v, want %v", sessions.getForUpdateIDs, wantLocks)
			}
			if tt.revoke {
				if !slices.Equal(sessions.revokedIDs, []uuid.UUID{targetID}) {
					t.Fatalf("revokedIDs = %v, want [%s]", sessions.revokedIDs, targetID)
				}
				if sessions.revokedAt[0].Before(before) || sessions.revokedAt[0].After(time.Now().UTC()) {
					t.Fatalf("revokedAt = %v, want within [%v, now]", sessions.revokedAt[0], before)
				}
			} else if len(sessions.revokedIDs) != 0 {
				t.Fatalf("revokedIDs = %v, want empty", sessions.revokedIDs)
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
	t.Parallel()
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
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				user, caller, csrf := activeSessionForTest(t)
				now := time.Now().UTC()
				if tt.callerRevoked {
					caller.RevokedAt = &now
				}
				users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
				sessions := &fakeSessionRepo{t: t, sess: caller, revokeAll: tt.persistErr, wantUserID: user.ID}
				service, err := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
				if err != nil {
					t.Fatal(err)
				}
				if err := service.RevokeAll(t.Context(), user.ID, caller.ID, csrf); !errors.Is(err, tt.wantErr) {
					t.Fatalf("RevokeAll() error = %v, want %v", err, tt.wantErr)
				}
				if users.getForUpdateCalls != 1 {
					t.Fatalf("getForUpdateCalls = %d, want 1", users.getForUpdateCalls)
				}
				if !slices.Equal(sessions.getForUpdateIDs, []uuid.UUID{caller.ID}) {
					t.Fatalf("getForUpdateIDs = %v, want [%s]", sessions.getForUpdateIDs, caller.ID)
				}
				if tt.callerRevoked {
					if sessions.revokeAllCalls != 0 {
						t.Fatalf("revokeAllCalls = %d, want 0", sessions.revokeAllCalls)
					}
				} else {
					if sessions.revokeAllCalls != 1 {
						t.Fatalf("revokeAllCalls = %d, want 1", sessions.revokeAllCalls)
					}
					if !sessions.revokeAllAt.Equal(now) {
						t.Fatalf("revokeAllAt = %v, want %v", sessions.revokeAllAt, now)
					}
				}
			})
		})
	}
}

func TestListActive(t *testing.T) {
	t.Parallel()
	storageErr := errors.New("session listing failed")
	for _, tt := range []struct {
		name       string
		storageErr error
	}{
		{name: "success"},
		{name: "storage failure", storageErr: storageErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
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
				if err != nil {
					t.Fatal(err)
				}
				got, err := service.ListActive(t.Context(), user.ID, caller.ID, params)
				if !errors.Is(err, tt.storageErr) {
					t.Fatalf("ListActive() error = %v, want %v", err, tt.storageErr)
				}
				if sessions.getCalls != 1 || users.getCalls != 1 || sessions.listActiveCalls != 1 {
					t.Fatalf("calls: sessions.get=%d users.get=%d listActive=%d, want 1/1/1",
						sessions.getCalls, users.getCalls, sessions.listActiveCalls)
				}
				if !sessions.listActiveAt.Equal(time.Now().UTC()) {
					t.Fatalf("listActiveAt = %v, want %v", sessions.listActiveAt, time.Now().UTC())
				}
				if !reflect.DeepEqual(sessions.listActiveParams, params) {
					t.Fatalf("listActiveParams = %+v, want %+v", sessions.listActiveParams, params)
				}
				want := page
				if tt.storageErr != nil {
					want = session.Page{}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("ListActive() = %+v, want %+v", got, want)
				}
			})
		})
	}
}
