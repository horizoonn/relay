//go:build component

package component

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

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

func openTestPool(ctx context.Context, t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("RELAY_DELIVERY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("RELAY_DELIVERY_TEST_DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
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

func newHTTPFixture(ctx context.Context, t *testing.T) httpFixture {
	t.Helper()
	pool := openTestPool(ctx, t)
	tx := postgres.NewTxManager(pool)
	repo := deliverypg.NewRepository(tx.Executor, 5*time.Second)
	service := delivery.NewService(repo, nil, tx)

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := accessjwt.NewIssuer("test", private)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := accessjwt.NewVerifier(map[string]ed25519.PublicKey{"test": public})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := deliveryhttp.NewServer(
		ctx.Done(),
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
