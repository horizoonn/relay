//go:build integration

package integration

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"

	"github.com/horizoonn/relay/delivery/internal/domain"
	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

type contentStub struct {
	item    uuid.UUID
	entered chan struct{}
	resume  chan struct{}
}

func (s contentStub) CheckItem(ctx context.Context, _, item uuid.UUID) error {
	if s.entered != nil {
		close(s.entered)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.item != item {
		return domain.ErrNotFound
	}
	return nil
}

func (s contentStub) GetItems(
	_ context.Context,
	_ uuid.UUID,
	_ []uuid.UUID,
) (map[uuid.UUID]delivery.ItemCard, error) {
	return map[uuid.UUID]delivery.ItemCard{s.item: {Type: "url"}}, nil
}

func fixture(
	t *testing.T,
) (context.Context, *pgxpool.Pool, *postgres.TxManager, *deliverypg.Repository) {
	t.Helper()
	pool := testutil.OpenPool(t, "RELAY_DELIVERY_TEST_DATABASE_URL", func(cfg *pgxpool.Config) {
		cfg.MaxConns = max(cfg.MaxConns, 16)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	tx := postgres.NewTxManager(pool)
	return ctx, pool, tx, deliverypg.NewRepository(tx.Executor, 5*time.Second)
}
