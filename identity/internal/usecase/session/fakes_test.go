package session_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

type fakeUserRepo struct {
	t *testing.T

	user domain.User
	err  error

	getCalls          int
	getForUpdateCalls int
	wantUserID        uuid.UUID
}

func (f *fakeUserRepo) GetUserByID(_ context.Context, userID uuid.UUID) (domain.User, error) {
	f.getCalls++
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected user GetUserByID id: got %v want %v", userID, f.wantUserID)
	}
	return f.user, f.err
}

func (f *fakeUserRepo) GetUserForUpdate(_ context.Context, userID uuid.UUID) (domain.User, error) {
	f.getForUpdateCalls++
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected user GetUserForUpdate id: got %v want %v", userID, f.wantUserID)
	}
	return f.user, f.err
}

type fakeSessionRepo struct {
	t *testing.T

	sess       domain.Session
	sessErr    error
	target     domain.Session
	targetErr  error
	cred       domain.RefreshCredential
	credErr    error
	page       session.Page
	pageErr    error
	revokeErr  error
	revokeAll  error
	wantUserID uuid.UUID
	wantHash   [32]byte

	getCalls         int
	getForUpdateIDs  []uuid.UUID
	revokedIDs       []uuid.UUID
	revokedAt        []time.Time
	revokeAllCalls   int
	revokeAllAt      time.Time
	listActiveCalls  int
	listActiveAt     time.Time
	listActiveParams session.ListParams
}

func (f *fakeSessionRepo) GetSession(_ context.Context, userID, sessionID uuid.UUID) (domain.Session, error) {
	f.getCalls++
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected session GetSession userID: got %v want %v", userID, f.wantUserID)
	}
	if f.sess.ID != uuid.Nil() && sessionID == f.sess.ID {
		return f.sess, f.sessErr
	}
	return f.sess, f.sessErr
}

func (f *fakeSessionRepo) GetSessionByRefreshHash(_ context.Context, hash [32]byte) (domain.Session, error) {
	if f.wantHash != ([32]byte{}) && hash != f.wantHash {
		f.t.Errorf("unexpected refresh hash in GetSessionByRefreshHash")
	}
	return f.sess, f.sessErr
}

func (f *fakeSessionRepo) GetSessionForUpdate(_ context.Context, userID, sessionID uuid.UUID) (domain.Session, error) {
	f.getForUpdateIDs = append(f.getForUpdateIDs, sessionID)
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected session GetSessionForUpdate userID: got %v want %v", userID, f.wantUserID)
	}
	if f.target.ID != uuid.Nil() && sessionID == f.target.ID && sessionID != f.sess.ID {
		return f.target, f.targetErr
	}
	return f.sess, f.sessErr
}

func (f *fakeSessionRepo) GetRefreshCredential(_ context.Context, hash [32]byte) (domain.RefreshCredential, error) {
	if f.wantHash != ([32]byte{}) && hash != f.wantHash {
		f.t.Errorf("unexpected refresh hash in GetRefreshCredential")
	}
	return f.cred, f.credErr
}

func (f *fakeSessionRepo) RotateRefreshCredential(context.Context, [32]byte, domain.RefreshCredential) error {
	f.t.Error("unexpected RotateRefreshCredential call")
	return errors.New("unexpected RotateRefreshCredential")
}

func (f *fakeSessionRepo) RevokeSession(_ context.Context, userID, sessionID uuid.UUID, at time.Time) error {
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected session RevokeSession userID: got %v want %v", userID, f.wantUserID)
	}
	f.revokedIDs = append(f.revokedIDs, sessionID)
	f.revokedAt = append(f.revokedAt, at)
	return f.revokeErr
}

func (f *fakeSessionRepo) RevokeAllSessions(_ context.Context, userID uuid.UUID, at time.Time) error {
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected session RevokeAllSessions userID: got %v want %v", userID, f.wantUserID)
	}
	f.revokeAllCalls++
	f.revokeAllAt = at
	return f.revokeAll
}

func (f *fakeSessionRepo) ListActiveSessions(
	_ context.Context,
	userID uuid.UUID,
	now time.Time,
	params session.ListParams,
) (session.Page, error) {
	if f.wantUserID != uuid.Nil() && userID != f.wantUserID {
		f.t.Errorf("unexpected session ListActiveSessions userID: got %v want %v", userID, f.wantUserID)
	}
	f.listActiveCalls++
	f.listActiveAt = now
	f.listActiveParams = params
	return f.page, f.pageErr
}

type directTransaction struct{}

func (directTransaction) WithinTransaction(
	ctx context.Context,
	fn func(context.Context) error,
) error {
	return fn(ctx)
}

type unusedIssuer struct{}

func (unusedIssuer) Issue(uuid.UUID, uuid.UUID, [32]byte, time.Time) (accessjwt.Token, error) {
	return accessjwt.Token{}, errors.New("unexpected signing")
}
