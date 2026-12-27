package postgres

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"
)

func TestLockMethodsRequireTransaction(t *testing.T) {
	t.Parallel()
	repo := NewRepository(func(context.Context) platformpg.Executor { return nil }, time.Second)
	ctx := t.Context()

	cases := []struct {
		name string
		call func() error
	}{
		{
			name: "LockClientRegistrations",
			call: func() error {
				return repo.LockClientRegistrations(ctx, uuid.New())
			},
		},
		{
			name: "LockItem",
			call: func() error {
				return repo.LockItem(ctx, uuid.New())
			},
		},
		{
			name: "LockDelivery",
			call: func() error {
				_, err := repo.LockDelivery(ctx, uuid.New(), uuid.New(), uuid.New())
				return err
			},
		},
		{
			name: "QuarantineLifecycle",
			call: func() error {
				return repo.QuarantineLifecycle(ctx, 0, 1, time.Now().UTC())
			},
		},
		{
			name: "RequireClient forUpdate",
			call: func() error {
				return repo.RequireClient(ctx, uuid.New(), uuid.New(), true)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, platformpg.ErrTransactionRequired) {
				t.Fatalf("%s() = %v, want ErrTransactionRequired", tc.name, err)
			}
		})
	}
}
