//go:build integration && searchperf

package integration

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/testutil"

	"github.com/horizoonn/relay/content/internal/usecase/search"
)

const searchPerformanceRows = 100_000

type searchQueryTrace struct {
	mu    sync.Mutex
	sql   string
	args  []any
	armed bool
}

func (trace *searchQueryTrace) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	trace.mu.Lock()
	if trace.armed {
		trace.sql = data.SQL
		trace.args = slices.Clone(data.Args)
		trace.armed = false
	}
	trace.mu.Unlock()
	return ctx
}

func (*searchQueryTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSearchPerformance(t *testing.T) {
	maintenanceDSN := os.Getenv("RELAY_CONTENT_TEST_MIGRATOR_DATABASE_URL")
	if maintenanceDSN == "" {
		t.Fatal("RELAY_CONTENT_TEST_MIGRATOR_DATABASE_URL must use the migrator role for the same isolated database")
	}
	trace := &searchQueryTrace{}
	pool := testutil.OpenPool(t, "RELAY_CONTENT_TEST_DATABASE_URL", func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = trace
	})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	owner := uuid.New()
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cleanupCancel()
		if _, cleanupErr := pool.Exec(cleanupCtx, `DELETE FROM content.items WHERE owner_id=$1`, owner); cleanupErr != nil {
			t.Errorf("remove search performance fixture: %v", cleanupErr)
		}
	})
	seedSearchPerformance(t, ctx, pool, owner)
	maintenance, err := pgx.Connect(ctx, maintenanceDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = maintenance.Close(context.Background()) }()
	if _, err := maintenance.Exec(ctx, `ANALYZE content.items`); err != nil {
		t.Fatalf("analyze performance fixture as migrator: %v", err)
	}

	repo := newTestRepository(func(context.Context) postgres.Executor {
		return pool
	}, 30*time.Second)
	service := search.NewService(repo)
	deep := search.Anchor{Tier: search.MatchTextSubstring}
	if err := pool.QueryRow(ctx, `
		SELECT id, last_captured_at FROM content.items
		WHERE owner_id=$1 AND source_type='text'
		ORDER BY last_captured_at DESC, id DESC OFFSET 39999 LIMIT 1`, owner,
	).Scan(&deep.ID, &deep.LastCapturedAt); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		query string
		after *search.Anchor
	}{
		{
			name:  "short title prefix",
			query: "Go",
		},
		{
			name:  "text substring",
			query: "PostgreSQL",
		},
		{
			name:  "deep text page",
			query: "PostgreSQL",
			after: &deep,
		},
		{
			name:  "punctuation only",
			query: "://",
		},
		{
			name:  "URL substring",
			query: "example.com/articles/99",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := search.Params{
				OwnerID: owner,
				Query:   tc.query,
				Limit:   20,
				After:   tc.after,
			}
			measureSearch(t, ctx, pool, trace, service, params, params.Limit)
		})
	}
	t.Run("accepted body corpus", testAcceptedBodySearchPerformance)
}

func measureSearch(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, trace *searchQueryTrace,
	service *search.Service, params search.Params, matches int,
) {
	t.Helper()
	run := func() {
		page, err := service.Search(ctx, params)
		if err != nil || len(page.Items) != matches {
			t.Fatalf("query %q: items=%d want=%d err=%v", params.Query, len(page.Items), matches, err)
		}
	}
	trace.mu.Lock()
	trace.sql, trace.args, trace.armed = "", nil, true
	trace.mu.Unlock()
	run()
	logSearchPlan(t, ctx, pool, trace)
	for range 5 {
		run()
	}
	samples := make([]time.Duration, 100)
	for i := range samples {
		started := time.Now()
		run()
		samples[i] = time.Since(started)
	}
	slices.Sort(samples)
	p95, p99 := samples[94], samples[98]
	t.Logf("query=%q deep=%t matches=%d p95=%s p99=%s", params.Query, params.After != nil, matches, p95, p99)
	if p95 > 500*time.Millisecond || p99 > 1500*time.Millisecond {
		t.Errorf("Search exceeds the documented p95/p99 target on this database")
	}
}

func seedSearchPerformance(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	owner uuid.UUID,
) {
	t.Helper()
	const query = `
		INSERT INTO content.items (
			id, owner_id, source_type, original_url, normalized_url, normalized_url_hash,
			source_text, display_title, review_status, created_at, updated_at, last_captured_at
		)
		SELECT gen_random_uuid(), $1,
			CASE WHEN n % 5 = 0 THEN 'url' ELSE 'text' END,
			CASE WHEN n % 5 = 0 THEN url END,
			CASE WHEN n % 5 = 0 THEN url END,
			CASE WHEN n % 5 = 0 THEN sha256(convert_to(url, 'UTF8')) END,
			CASE WHEN n % 5 <> 0 THEN 'Notes about backend APIs, search and PostgreSQL item ' || n END,
			CASE WHEN n % 3 = 0 THEN 'Go backend guide ' || n ELSE 'Saved page ' || n END,
			'none', now() - n * interval '1 second', now() - n * interval '1 second',
			now() - n * interval '1 second'
		FROM generate_series(1, $2::integer) AS n
		CROSS JOIN LATERAL (SELECT 'https://example.com/articles/' || n AS url) AS source
	`
	if _, err := pool.Exec(ctx, query, owner, searchPerformanceRows); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM content.items WHERE owner_id=$1`, owner).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != searchPerformanceRows {
		t.Fatalf("seeded rows = %d, want %d", count, searchPerformanceRows)
	}
	t.Logf("seeded %d items: 80%% text, 20%% URL", count)
}

func logSearchPlan(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	trace *searchQueryTrace,
) {
	t.Helper()
	trace.mu.Lock()
	sql := trace.sql
	args := slices.Clone(trace.args)
	trace.armed = false
	trace.mu.Unlock()
	if sql == "" {
		t.Fatal("search SQL was not captured for EXPLAIN")
	}
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("EXPLAIN (ANALYZE, BUFFERS):\n%s", plan.String())
}

func testAcceptedBodySearchPerformance(t *testing.T) {
	trace := &searchQueryTrace{}
	pool := testutil.OpenPool(t, "RELAY_CONTENT_TEST_DATABASE_URL", func(cfg *pgxpool.Config) {
		cfg.ConnConfig.Tracer = trace
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	owner := uuid.New()
	cleanupOwner(t, pool, owner)
	if _, err := pool.Exec(
		ctx,
		`
			INSERT INTO content.items (
				id, owner_id, source_type, original_url, normalized_url, normalized_url_hash,
				review_status, created_at, updated_at, last_captured_at
			)
			SELECT gen_random_uuid(), $1, 'url', url, url, sha256(convert_to(url, 'UTF8')),
				'none', now(), now(), now()
			FROM generate_series(1, 1000) n
			CROSS JOIN LATERAL (SELECT 'https://example.com/search-body/' || n AS url) u
		`,
		owner,
	); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("Concurrency workers transactions durable enrichment article content. ", 150)
	started := time.Now()
	if _, err := pool.Exec(
		ctx,
		`
			INSERT INTO content.item_enrichments (
				item_id, run_id, generation, result_id, title, description, plain_text,
				metadata_available, body_available, text_truncated, extractor_version, processed_at
			)
			SELECT id, gen_random_uuid(), 1, gen_random_uuid(), 'Saved card', 'Generic article',
				$2, true, true, false, 'performance', now()
			FROM content.items
			WHERE owner_id = $1
		`,
		owner,
		body,
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("accepted snapshots=1000 body_bytes=%d insertion_with_projections=%s", len(body), time.Since(started))
	maintenance, err := pgx.Connect(ctx, os.Getenv("RELAY_CONTENT_TEST_MIGRATOR_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = maintenance.Close(context.Background()) }()
	for _, table := range []string{"content.items", "content.item_enrichments"} {
		if _, err := maintenance.Exec(ctx, "ANALYZE "+table); err != nil {
			t.Fatal(err)
		}
	}

	repo := newTestRepository(func(context.Context) postgres.Executor { return pool }, 5*time.Second)
	service := search.NewService(repo)
	for _, tc := range []struct {
		query   string
		matches int
	}{{
		query:   "PostgreSQL",
		matches: 0,
	}, {
		query:   "absentneedle",
		matches: 0,
	}, {
		query:   "workers",
		matches: 20,
	}} {
		measureSearch(t, ctx, pool, trace, service, search.Params{
			OwnerID: owner,
			Query:   tc.query,
			Limit:   20,
		}, tc.matches)
	}
	var tableBytes, indexBytes int64
	if err := pool.QueryRow(
		ctx,
		`SELECT pg_table_size('content.item_enrichments'),pg_indexes_size('content.item_enrichments')`,
	).Scan(&tableBytes, &indexBytes); err != nil {
		t.Fatal(err)
	}
	t.Logf("enrichment_relation_bytes=%d index_bytes=%d (all rows in isolated database)", tableBytes, indexBytes)
}
