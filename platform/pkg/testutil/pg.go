package testutil

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func OpenPool(t *testing.T, envVar string, configure ...func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv(envVar)
	if dsn == "" {
		t.Fatalf("%s is required", envVar)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse %s: %v", envVar, err)
	}
	for _, fn := range configure {
		if fn != nil {
			fn(cfg)
		}
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open %s pool: %v", envVar, err)
	}
	t.Cleanup(pool.Close)
	if err = pool.Ping(t.Context()); err != nil {
		t.Fatalf("ping %s: %v", envVar, err)
	}
	return pool
}
