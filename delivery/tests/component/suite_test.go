//go:build component

package component

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/platform/pkg/testutil"

	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
	deliveryhttp "github.com/horizoonn/relay/delivery/internal/transport/http/deliveryv1"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

type httpFixture struct {
	pool    *pgxpool.Pool
	repo    *deliverypg.Repository
	service *delivery.Service
	issuer  *accessjwt.Issuer
	handler http.Handler
}

func cleanupOwner(t *testing.T, pool *pgxpool.Pool, ownerID uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(ctx, `DELETE FROM delivery.deliveries WHERE owner_id = $1`, ownerID)
		_, _ = pool.Exec(ctx, `DELETE FROM delivery.send_receipts WHERE owner_id = $1`, ownerID)
		_, _ = pool.Exec(ctx, `DELETE FROM delivery.clients WHERE owner_id = $1`, ownerID)
	})
}

func newHTTPFixture(t *testing.T, shutdown <-chan struct{}) httpFixture {
	t.Helper()
	pool := testutil.OpenPool(t, "RELAY_DELIVERY_TEST_DATABASE_URL")
	tx := postgres.NewTxManager(pool)
	repo := deliverypg.NewRepository(tx.Executor, 5*time.Second)
	service := delivery.NewService(repo, nil, tx)

	issuer, verifier := testutil.NewAccessJWT(t, "test")
	handler, err := deliveryhttp.NewServer(
		shutdown,
		service,
		verifier,
		"https://relay.example",
		strings.Repeat("k", 32),
		zap.NewNop(),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	return httpFixture{
		pool:    pool,
		repo:    repo,
		service: service,
		issuer:  issuer,
		handler: handler,
	}
}
