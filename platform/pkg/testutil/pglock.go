package testutil

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func WaitForBlocked(t *testing.T, pool *pgxpool.Pool, blockerPID int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	const query = `
		SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database()
				AND usename = current_user
				AND wait_event_type = 'Lock'
				AND $1::integer = ANY(pg_blocking_pids(pid))
		)`
	for {
		var blocked bool
		if err := pool.QueryRow(ctx, query, blockerPID).Scan(&blocked); err != nil {
			t.Fatalf("inspect PostgreSQL lock wait: %v", err)
		}
		if blocked {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("query was not blocked by PID %d before deadline: %v", blockerPID, ctx.Err())
		}
	}
}
