package postgres

import (
	"errors"
	"reflect"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
)

type fakeRow struct {
	values []any
}

func (r fakeRow) Scan(dest ...any) error {
	for i, d := range dest {
		if r.values[i] == nil {
			continue
		}
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(r.values[i]))
	}
	return nil
}

func TestScanRejectsInvalidEntities(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	userID := uuid.NewV7()
	if _, err := scanUser(fakeRow{values: []any{
		userID,
		"person@example.com",
		(*time.Time)(nil),
		domain.UserState("invalid"),
		now,
		now,
	}}, "test"); !errors.Is(err, domain.ErrInvalidUser) {
		t.Fatalf("invalid user restored: %v", err)
	}
	hash := make([]byte, 32)
	hash[0] = 1
	sessionID := uuid.NewV7()
	if _, err := scanSession(fakeRow{values: []any{
		sessionID,
		userID,
		hash,
		now,
		now,
		now,
		now.Add(domain.MaxSessionLifetime + time.Second),
		(*time.Time)(nil),
	}}, "test"); !errors.Is(err, domain.ErrInvalidSession) {
		t.Fatalf("invalid session restored: %v", err)
	}
	if _, err := scanRefreshCredential(fakeRow{values: []any{
		hash,
		sessionID,
		int64(-1),
		now,
		now.Add(time.Hour),
		(*time.Time)(nil),
	}}); !errors.Is(err, domain.ErrInvalidRefreshCredential) {
		t.Fatalf("invalid credential restored: %v", err)
	}
}

func TestScanPreservesExpiredRevokedSession(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	hash := make([]byte, 32)
	hash[0] = 1
	revokedAt := now.Add(time.Minute)
	sess, err := scanSession(fakeRow{values: []any{
		uuid.NewV7(),
		uuid.NewV7(),
		hash,
		now,
		now,
		now,
		now.Add(time.Hour),
		&revokedAt,
	}}, "test")
	if err != nil || sess.RevokedAt == nil || sess.Active(now.Add(2*time.Hour)) {
		t.Fatalf("valid historical session rejected: %v", err)
	}
}
