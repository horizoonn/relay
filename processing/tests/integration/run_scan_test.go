//go:build integration

package integration

import (
	"context"
	"encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/repository/postgres"
)

func seedScanRun(t *testing.T, pool *pgxpool.Pool, state domain.RunState, at time.Time) domain.Run {
	t.Helper()
	run, err := domain.NewRun(uuid.New(), uuid.New(), 1, at)
	if err != nil {
		t.Fatal(err)
	}
	cleanupRun(t, pool, run)
	snapshot := run.Snapshot()
	snapshot.State = state
	var resultID, hash, outcome, completed any
	if state == domain.RunResultPending || state == domain.RunCompleted {
		snapshot.ResultID, snapshot.ResultOutcome = uuid.New(), domain.OutcomeReady
		snapshot.ResultHash[0] = 1
		resultID, hash, outcome = snapshot.ResultID, snapshot.ResultHash[:], snapshot.ResultOutcome
	}
	if state == domain.RunCompleted || state == domain.RunCancelled {
		snapshot.CompletedAt = at
		completed = at
	}
	run = restoreRunForTest(t, snapshot)
	_, err = pool.Exec(
		t.Context(),
		`
			INSERT INTO processing.runs (
				run_id, item_id, generation, operation, state, result_id, result_hash,
				result_outcome, created_at, updated_at, completed_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $10)
		`,
		run.ID(),
		run.ItemID(),
		run.Generation(),
		run.Operation(),
		state,
		resultID,
		hash,
		outcome,
		at,
		completed,
	)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func scanRuns(
	t *testing.T,
	repo *postgres.Repository,
	params domain.RunScanParams,
) domain.RunScanPage {
	t.Helper()
	page, err := repo.ScanUnfinishedRuns(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func scanRunIDs(page domain.RunScanPage) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(page.Runs))
	for _, run := range page.Runs {
		ids = append(ids, run.RunID)
	}
	return ids
}

func TestUnfinishedRunScanPaginationAndStates(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	through := at.Add(time.Minute)
	runs := []domain.Run{
		seedScanRun(t, pool, domain.RunPending, at),
		seedScanRun(t, pool, domain.RunResultPending, at),
		seedScanRun(t, pool, domain.RunPending, at.Add(time.Second)),
		seedScanRun(t, pool, domain.RunResultPending, through),
	}
	seedScanRun(t, pool, domain.RunCompleted, at)
	seedScanRun(t, pool, domain.RunCancelled, at)
	seedScanRun(t, pool, domain.RunPending, through.Add(time.Microsecond))
	slices.SortFunc(runs, func(a, b domain.Run) int {
		if order := a.CreatedAt().Compare(b.CreatedAt()); order != 0 {
			return order
		}
		return strings.Compare(a.ID().String(), b.ID().String())
	})
	expected := make([]uuid.UUID, 0, len(runs))
	for _, run := range runs {
		expected = append(expected, run.ID())
	}
	for _, limit := range []int{1, 2, len(runs), domain.MaxRunScanBatch} {
		params := domain.RunScanParams{
			CreatedThrough: through,
			Limit:          limit,
		}
		got := make([]uuid.UUID, 0, len(runs))
		for pages := 0; ; pages++ {
			if pages > len(runs) {
				t.Fatal("scan did not terminate")
			}
			page := scanRuns(t, repo, params)
			if len(page.Runs) > limit {
				t.Fatal("page exceeded limit")
			}
			got = append(got, scanRunIDs(page)...)
			for _, candidate := range page.Runs {
				found := false
				for _, run := range runs {
					if candidate.RunID == run.ID() {
						found = true
						if candidate.ItemID != run.ItemID() ||
							candidate.Generation != run.Generation() ||
							candidate.State != run.State() ||
							!candidate.CreatedAt.Equal(run.CreatedAt()) {
							t.Fatal("candidate identity changed", candidate)
						}
					}
				}
				if !found {
					t.Fatal("ineligible run returned", candidate)
				}
			}
			if page.Next == nil {
				break
			}
			last := page.Runs[len(page.Runs)-1]
			if page.Next.RunID != last.RunID || !page.Next.CreatedAt.Equal(last.CreatedAt) {
				t.Fatal("cursor not anchored to last returned run")
			}
			params.After = page.Next
		}
		if !reflect.DeepEqual(got, expected) {
			t.Fatal("scan skipped, duplicated or reordered runs", limit, got, expected)
		}
	}
	empty := scanRuns(t, repo, domain.RunScanParams{
		CreatedThrough: at.Add(-time.Microsecond),
		Limit:          1,
	})
	if len(empty.Runs) != 0 || empty.Next != nil {
		t.Fatal("empty scan returned a continuation")
	}
	last := runs[len(runs)-1]
	terminal := scanRuns(t, repo, domain.RunScanParams{
		CreatedThrough: through,
		After: &domain.RunScanCursor{
			CreatedAt: last.CreatedAt(),
			RunID:     last.ID(),
		},
		Limit: 1,
	})
	if len(terminal.Runs) != 0 || terminal.Next != nil {
		t.Fatal("cursor end repeated a run")
	}
}

func TestUnfinishedRunScanChangesBetweenPages(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	first := seedScanRun(t, pool, domain.RunPending, at)
	removed := seedScanRun(t, pool, domain.RunPending, at.Add(time.Second))
	third := seedScanRun(t, pool, domain.RunPending, at.Add(2*time.Second))
	through := at.Add(3 * time.Second)
	params := domain.RunScanParams{
		CreatedThrough: through,
		Limit:          1,
	}
	page := scanRuns(t, repo, params)
	if !reflect.DeepEqual(scanRunIDs(page), []uuid.UUID{first.ID()}) || page.Next == nil {
		t.Fatal("unexpected first page")
	}
	params.After = page.Next
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE processing.runs SET updated_at=$2 WHERE run_id=$1`,
		first.ID(),
		through.Add(time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, cancelErr := tx.CancelRun(ctx, removed.ID(), through)
		return cancelErr
	}); err != nil {
		t.Fatal(err)
	}
	late := seedScanRun(t, pool, domain.RunPending, at.Add(-time.Second))
	newer := seedScanRun(t, pool, domain.RunPending, through.Add(time.Microsecond))
	page = scanRuns(t, repo, params)
	if !reflect.DeepEqual(scanRunIDs(page), []uuid.UUID{third.ID()}) || page.Next != nil {
		t.Fatal("continuation ignored state changes or repeated updated run", page)
	}
	params.After = nil
	params.Limit = domain.MaxRunScanBatch
	page = scanRuns(t, repo, params)
	if !reflect.DeepEqual(scanRunIDs(page), []uuid.UUID{late.ID(), first.ID(), third.ID()}) {
		t.Fatal("next sweep lost late arrival", page)
	}
	params.CreatedThrough = through.Add(time.Second)
	page = scanRuns(t, repo, params)
	if !reflect.DeepEqual(scanRunIDs(page), []uuid.UUID{late.ID(), first.ID(), third.ID(), newer.ID()}) {
		t.Fatal("new sweep did not include newer run", page)
	}
}

func TestUnfinishedRunScanDoesNotLockOrMutateRuns(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	run := seedScanRun(t, pool, domain.RunPending, at)
	holder := heldTransaction(t, pool)
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_xact_lock(7102,hashtext($1))`, run.ItemID().String()); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(t.Context(), `SELECT run_id FROM processing.runs WHERE run_id=$1 FOR UPDATE`, run.ID()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	page, discoveryErr := repo.ScanUnfinishedRuns(ctx, domain.RunScanParams{
		CreatedThrough: at,
		Limit:          1,
	})
	if discoveryErr != nil || !reflect.DeepEqual(scanRunIDs(page), []uuid.UUID{run.ID()}) {
		t.Fatal("scan waited for mutation locks or wrote in read-only transaction", discoveryErr)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		stored, getErr := tx.GetRun(ctx, run.ID())
		if getErr != nil {
			return getErr
		}
		snapshot := stored.Snapshot()
		snapshot.CreatedAt = snapshot.CreatedAt.UTC()
		snapshot.UpdatedAt = snapshot.UpdatedAt.UTC()
		if !reflect.DeepEqual(snapshot, run.Snapshot()) {
			return errors.New("discovery mutated run")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		return tx.RecordCancellation(ctx, run.ItemID(), run.Generation(), at)
	}); err != nil {
		t.Fatal(err)
	}
	replacementErr := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		locked, lockErr := tx.LockRun(ctx, page.Runs[0].RunID)
		if lockErr != nil {
			return lockErr
		}
		_, lockErr = tx.PrepareJobReplacement(ctx, locked, domain.PhaseExtract, 0)
		return lockErr
	})
	if !errors.Is(replacementErr, domain.ErrRunCancelled) {
		t.Fatal("stale scan bypassed deletion guard", replacementErr)
	}
}

func TestUnfinishedRunScanFindsCorruptPayloadTargets(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	run := seedScanRun(t, pool, domain.RunResultPending, at)
	resultHash := run.ResultHash()
	if _, err := pool.Exec(
		t.Context(),
		`INSERT INTO processing.results(run_id,result_id,schema_version,payload,payload_hash,created_at) VALUES($1,$2,1,$3,$4,$5)`,
		run.ID(),
		run.ResultID(),
		[]byte{0xff},
		resultHash[:],
		at,
	); err != nil {
		t.Fatal(err)
	}
	err := repo.WithinTransaction(t.Context(), func(ctx context.Context, tx *postgres.Tx) error {
		_, resultErr := tx.GetResult(ctx, run.ID())
		return resultErr
	})
	if !errors.Is(err, domain.ErrCorruptResult) {
		t.Fatal("fixture must contain corrupt payload", err)
	}
	page := scanRuns(t, repo, domain.RunScanParams{
		CreatedThrough: at,
		Limit:          1,
	})
	if len(page.Runs) != 1 ||
		page.Runs[0].RunID != run.ID() ||
		page.Runs[0].ItemID != run.ItemID() ||
		page.Runs[0].Generation != run.Generation() {
		t.Fatal("corrupt result blocked authoritative target discovery", page)
	}
	var payload []byte
	if err := pool.QueryRow(
		t.Context(),
		`SELECT payload FROM processing.results WHERE run_id=$1`,
		run.ID(),
	).Scan(&payload); err != nil ||
		!reflect.DeepEqual(payload, []byte{0xff}) {
		t.Fatal("scan rewrote corrupt result", err)
	}
}

func TestUnfinishedRunScanRejectsInvalidBounds(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, params := range []domain.RunScanParams{
		{CreatedThrough: at, Limit: 0},
		{CreatedThrough: at, Limit: domain.MaxRunScanBatch + 1},
		{Limit: 1},
		{CreatedThrough: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Limit: 1},
		{CreatedThrough: at, After: &domain.RunScanCursor{CreatedAt: at}, Limit: 1},
		{CreatedThrough: at, After: &domain.RunScanCursor{RunID: uuid.New()}, Limit: 1},
		{CreatedThrough: at, After: &domain.RunScanCursor{CreatedAt: at.Add(time.Microsecond), RunID: uuid.New()}, Limit: 1},
	} {
		if _, err := repo.ScanUnfinishedRuns(t.Context(), params); !errors.Is(err, domain.ErrInvalidRunScan) {
			t.Fatal("invalid bounds accepted", params, err)
		}
	}
}

func TestUnfinishedRunScanHasUsablePartialIndexWithTerminalHistory(t *testing.T) {
	pool := testPool(t)
	repo, _ := testRepo(t, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	group, _ := fixture(t)
	cleanupRun(t, pool, group)
	_, err := pool.Exec(
		t.Context(),
		`
			INSERT INTO processing.runs (
				run_id, item_id, generation, operation, state, created_at, updated_at, completed_at
			)
			SELECT gen_random_uuid(), $1, n, 'extract_web',
				CASE WHEN n <= 100 THEN 'pending' ELSE 'cancelled' END,
				$2::timestamptz - n * interval '1 second',
				$2::timestamptz - n * interval '1 second',
				CASE WHEN n <= 100 THEN NULL ELSE $2::timestamptz END
			FROM generate_series(1, 5100) n
		`,
		group.ItemID(),
		at,
	)
	if err != nil {
		t.Fatal(err)
	}
	params := domain.RunScanParams{
		CreatedThrough: at,
		Limit:          50,
	}
	page := scanRuns(t, repo, params)
	if len(page.Runs) != 50 || page.Next == nil {
		t.Fatal("bounded scan failed with terminal history", page)
	}
	for _, candidate := range page.Runs {
		if candidate.ItemID != group.ItemID() || candidate.Generation > 100 {
			t.Fatal("terminal history leaked into scan", candidate)
		}
	}
	for _, after := range []*domain.RunScanCursor{nil, page.Next} {
		query := `
			EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)
			SELECT run_id, item_id, generation, state, created_at
			FROM processing.runs
			WHERE state NOT IN ('completed', 'cancelled') AND created_at <= $1
		`
		args := []any{at, 51}
		if after != nil {
			query += ` AND (created_at, run_id) > ($3, $4)`
			args = append(args, after.CreatedAt, after.RunID)
		}
		query += ` ORDER BY created_at, run_id LIMIT $2`
		var raw []byte
		if err := pool.QueryRow(t.Context(), query, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct{ Plan scanPlan }
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatal("decode query plan", err)
		}
		t.Logf("planner-selected discovery query plan: %s", raw)
		err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL enable_seqscan=off`); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), query, args...).Scan(&raw)
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || !plans[0].Plan.usesIndex("runs_unfinished_idx") {
			t.Fatal("partial index is not usable for discovery", string(raw), err)
		}
		t.Logf("index-eligibility discovery query plan: %s", raw)
	}
}

type scanPlan struct {
	IndexName string `json:"Index Name"`
	Plans     []scanPlan
}

func (p scanPlan) usesIndex(name string) bool {
	if p.IndexName == name {
		return true
	}
	for _, child := range p.Plans {
		if child.usesIndex(name) {
			return true
		}
	}
	return false
}
