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

	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
)

func newTestRepository(executor postgres.ExecutorFunc, timeout time.Duration) *contentpg.Repository {
	return contentpg.NewRepository(executor, timeout)
}

func testPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool := testutil.OpenPool(t, "RELAY_CONTENT_TEST_DATABASE_URL", func(cfg *pgxpool.Config) {
		cfg.MaxConns = max(cfg.MaxConns, 16)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return pool, ctx
}

func cleanupOwner(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		for _, query := range []string{
			`DELETE FROM content.outbox WHERE aggregate_id IN (SELECT id FROM content.items WHERE owner_id=$1 UNION SELECT item_id FROM content.idempotency_records WHERE owner_id=$1)`,
			`DELETE FROM content.item_tombstones WHERE item_id IN (SELECT id FROM content.items WHERE owner_id=$1 UNION SELECT item_id FROM content.idempotency_records WHERE owner_id=$1)`,
			`DELETE FROM content.processing_retry_receipts WHERE owner_id=$1`,
		} {
			if _, err := pool.Exec(ctx, query, owner); err != nil {
				t.Errorf("cleanup processing records: %v", err)
			}
		}

		if _, err := pool.Exec(ctx, `DELETE FROM content.idempotency_records WHERE owner_id = $1`, owner); err != nil {
			t.Errorf("delete receipts: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM content.items WHERE owner_id = $1`, owner); err != nil {
			t.Errorf("delete items: %v", err)
		}
	})
}
