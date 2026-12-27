package domain

import (
	"errors"
	"testing"
	"time"
	"uuid"
)

func TestRefreshDecision(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	session, err := NewSession(uuid.NewV7(), [32]byte{1}, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	credential := RefreshCredential{
		TokenHash: [32]byte{2},
		SessionID: session.ID,
		CreatedAt: session.CreatedAt,
		ExpiresAt: session.ExpiresAt,
	}
	for _, tc := range []struct {
		name string
		age  time.Duration
		used bool
		want RefreshDecision
	}{
		{
			name: "unused",
			age:  0,
			used: false,
			want: RefreshRotate,
		},
		{
			name: "early replay",
			age:  time.Second,
			used: true,
			want: RefreshConflict,
		},
		{
			name: "at reuse boundary",
			age:  RefreshReuseWindow,
			used: true,
			want: RefreshConflict,
		},
		{
			name: "late replay",
			age:  RefreshReuseWindow + time.Microsecond,
			used: true,
			want: RefreshRevoke,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := credential
			if tc.used {
				used := now.Add(-tc.age)
				c.UsedAt = &used
			}
			got, err := session.DecideRefresh(c, now)
			if err != nil || got != tc.want {
				t.Fatal(got, err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*RefreshCredential)
	}{
		{
			name:   "foreign session",
			change: func(c *RefreshCredential) { c.SessionID = uuid.NewV7() },
		},
		{
			name:   "expiry beyond session",
			change: func(c *RefreshCredential) { c.ExpiresAt = session.ExpiresAt.Add(time.Second) },
		},
		{
			name:   "future use",
			change: func(c *RefreshCredential) { future := now.Add(time.Second); c.UsedAt = &future },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := credential
			tc.change(&c)
			if _, err := session.DecideRefresh(c, now); !errors.Is(err, ErrInvalidRefreshCredential) {
				t.Fatal(err)
			}
		})
	}
}
