package session_test

import (
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

func TestGetCurrent(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Add(-time.Minute)
	user, err := domain.NewUser("user@example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	current, err := domain.NewSession(user.ID, [32]byte{1}, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	storageErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name     string
		change   func(*fakeUserRepo, *fakeSessionRepo)
		want     error
		readUser bool
	}{
		{
			name:     "active",
			readUser: true,
			change:   func(*fakeUserRepo, *fakeSessionRepo) {},
			want:     nil,
		},
		{
			name: "revoked",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sess.RevokedAt = &now
			},
			want: session.ErrUnauthenticated,
		},
		{
			name: "expired",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sess.ExpiresAt = now.Add(time.Second)
			},
			want: session.ErrUnauthenticated,
		},
		{
			name: "future",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				future := time.Now().Add(time.Hour)
				s.sess.CreatedAt = future
				s.sess.AuthenticatedAt = future
				s.sess.LastSeenAt = future
				s.sess.ExpiresAt = future.Add(time.Hour)
			},
			want: session.ErrUnauthenticated,
		},
		{
			name:     "disabled",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo) {
				u.user.State = domain.UserDisabled
			},
			want: session.ErrUnauthenticated,
		},
		{
			name:     "missing user",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo) {
				u.err = domain.ErrNotFound
			},
			want: session.ErrUnauthenticated,
		},
		{
			name: "missing session",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sessErr = domain.ErrNotFound
			},
			want: session.ErrUnauthenticated,
		},
		{
			name: "foreign session",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sess.UserID = uuid.NewV7()
			},
			want: session.ErrUnauthenticated,
		},
		{
			name: "wrong session",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sess.ID = uuid.NewV7()
			},
			want: session.ErrUnauthenticated,
		},
		{
			name:     "user storage failure",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo) {
				u.err = storageErr
			},
			want: storageErr,
		},
		{
			name: "session storage failure",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sessErr = storageErr
			},
			want: storageErr,
		},
		{
			name:     "invalid stored user",
			readUser: true,
			change: func(u *fakeUserRepo, _ *fakeSessionRepo) {
				u.user.Email = "invalid"
			},
			want: domain.ErrInvalidUser,
		},
		{
			name: "invalid stored session",
			change: func(_ *fakeUserRepo, s *fakeSessionRepo) {
				s.sess.CSRFHash = [32]byte{}
			},
			want: domain.ErrInvalidSession,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			users := &fakeUserRepo{t: t, user: user, wantUserID: user.ID}
			sessions := &fakeSessionRepo{t: t, sess: current, wantUserID: user.ID}
			tc.change(users, sessions)
			service, newErr := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
			if newErr != nil {
				t.Fatal(newErr)
			}
			result, getErr := service.GetCurrent(t.Context(), user.ID, current.ID)
			if !errors.Is(getErr, tc.want) {
				t.Fatalf("unexpected error: %v", getErr)
			}
			if sessions.getCalls != 1 {
				t.Fatalf("expected 1 session Get call, got %d", sessions.getCalls)
			}
			wantUserCalls := 0
			if tc.readUser {
				wantUserCalls = 1
			}
			if users.getCalls != wantUserCalls {
				t.Fatalf("expected %d user Get calls, got %d", wantUserCalls, users.getCalls)
			}
			if tc.want == nil {
				if result.User.ID != user.ID || result.Session.ID != current.ID {
					t.Fatal("incorrect current session")
				}
			} else if result != (session.Current{}) {
				t.Fatal("failure returned user or session data")
			}
		})
	}
}

func TestGetCurrentRejectsEmptyIDs(t *testing.T) {
	users := &fakeUserRepo{t: t}
	sessions := &fakeSessionRepo{t: t}
	service, err := session.NewService(users, sessions, directTransaction{}, unusedIssuer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][2]uuid.UUID{{uuid.Nil(), uuid.NewV7()}, {uuid.NewV7(), uuid.Nil()}} {
		if _, err := service.GetCurrent(t.Context(), ids[0], ids[1]); !errors.Is(err, session.ErrUnauthenticated) {
			t.Fatal(err)
		}
	}
	if users.getCalls != 0 || sessions.getCalls != 0 {
		t.Fatal("empty IDs should not query repositories")
	}
}
