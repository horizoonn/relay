//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"

	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	"github.com/horizoonn/relay/content/internal/usecase/retention"
)

type retentionFixture struct {
	pool  *pgxpool.Pool
	repo  *contentpg.Repository
	tx    *postgres.TxManager
	owner uuid.UUID
	ids   []uuid.UUID
	now   time.Time
}

func newRetentionFixture(t *testing.T) (*retentionFixture, context.Context) {
	t.Helper()
	pool, ctx := testPool(t)
	tx := postgres.NewTxManager(pool)
	f := &retentionFixture{
		pool:  pool,
		repo:  newTestRepository(tx.Executor, 5*time.Second),
		tx:    tx,
		owner: uuid.New(),
		now:   time.Now().UTC().Truncate(time.Microsecond),
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range f.ids {
			for _, query := range []string{
				`DELETE FROM content.outbox WHERE aggregate_id=$1`,
				`DELETE FROM content.item_tombstones WHERE item_id=$1`,
			} {
				if _, err := pool.Exec(cleanupCtx, query, id); err != nil {
					t.Error(err)
				}
			}
		}
		if _, err := pool.Exec(
			cleanupCtx,
			`DELETE FROM content.processing_retry_receipts WHERE owner_id=$1`,
			f.owner,
		); err != nil {
			t.Error(err)
		}
	})
	return f, ctx
}

func (f *retentionFixture) seed(
	t *testing.T,
	ctx context.Context,
	published *time.Time,
	quarantine bool,
	deleted time.Time,
) uuid.UUID {
	t.Helper()
	id := uuid.New()
	f.ids = append(f.ids, id)
	old := f.now.Add(-retention.Period - time.Hour)
	if _, err := f.pool.Exec(
		ctx,
		`
			INSERT INTO content.outbox (
				event_id, event_type, aggregate_id, event_version, payload, created_at,
				next_attempt_at, published_at
			)
			VALUES ($1, 'content.item.deleted.v1', $2, 1, '{}', $3, $3, $4)
		`,
		uuid.New(),
		id,
		old,
		published,
	); err != nil {
		t.Fatal(err)
	}
	if quarantine {
		if _, err := f.pool.Exec(
			ctx,
			`UPDATE content.outbox SET quarantined_at=$2,quarantine_reason='invalid_event' WHERE aggregate_id=$1`,
			id,
			old,
		); err != nil {
			t.Fatal(err)
		}
	}
	if !deleted.IsZero() {
		if _, err := f.pool.Exec(
			ctx,
			`INSERT INTO content.item_tombstones(item_id,deleted_generation,event_version,deleted_at)VALUES($1,2,2,$2)`,
			id,
			deleted,
		); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func (f *retentionFixture) retry(t *testing.T, ctx context.Context, key string, expiry time.Time) {
	t.Helper()
	if _, err := f.pool.Exec(
		ctx,
		`
			INSERT INTO content.processing_retry_receipts (
				owner_id, idempotency_key, item_id, fingerprint_version, request_fingerprint,
				created_at, expires_at
			)
			VALUES ($1, $2, $3, 1, $4, $5, $6)
		`,
		f.owner,
		key,
		uuid.New(),
		make([]byte, 32),
		expiry.Add(-24*time.Hour),
		expiry,
	); err != nil {
		t.Fatal(err)
	}
}

func TestContentRetentionUsesPublicationAgeAndProtectsPendingDeletion(t *testing.T) {
	f, ctx := newRetentionFixture(t)
	old := f.now.Add(-retention.Period - time.Hour)
	boundary := f.now.Add(-retention.Period)
	expired := f.seed(t, ctx, &old, false, old)
	pending := f.seed(t, ctx, nil, false, old)
	quarantined := f.seed(t, ctx, nil, true, old)
	recent := f.seed(t, ctx, &f.now, false, time.Time{})
	exact := f.seed(t, ctx, &boundary, false, boundary)
	f.retry(t, ctx, "expired", f.now.Add(-retention.ReceiptGrace))
	f.retry(t, ctx, "grace", f.now.Add(-retention.ReceiptGrace+time.Microsecond))
	stats, err := retention.NewService(f.repo, f.tx).Batch(ctx, f.now)
	if err != nil || stats != (retention.Stats{
		Published:     1,
		Tombstones:    1,
		RetryReceipts: 1,
	}) {
		t.Fatal(stats, err)
	}
	for _, id := range []uuid.UUID{pending, quarantined, exact} {
		var events, markers int
		if err = f.pool.QueryRow(
			ctx,
			`SELECT (SELECT count(*) FROM content.outbox WHERE aggregate_id=$1),(SELECT count(*) FROM content.item_tombstones WHERE item_id=$1)`,
			id,
		).Scan(&events, &markers); err != nil ||
			events != 1 ||
			markers != 1 {
			t.Fatal("protected pending/quarantine/boundary deleted", events, markers, err)
		}
	}
	var count int
	if err = f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
		recent,
	).Scan(&count); err != nil ||
		count != 1 {
		t.Fatal("publication age confused with event age", count, err)
	}
	if err = f.pool.QueryRow(
		ctx,
		`SELECT count(*) FROM content.item_tombstones WHERE item_id=$1`,
		expired,
	).Scan(&count); err != nil ||
		count != 0 {
		t.Fatal(count, err)
	}
	if err = f.repo.MarkOutboxPublished(ctx, eventForAggregate(t, ctx, f.pool, pending), f.now); err != nil {
		t.Fatal(err)
	}
	stats, err = retention.NewService(f.repo, f.tx).Batch(ctx, f.now)
	if err != nil || stats.Published != 0 || stats.Tombstones != 1 {
		t.Fatal(stats, err)
	}
}

func eventForAggregate(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	id uuid.UUID,
) uuid.UUID {
	t.Helper()
	var event uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT event_id FROM content.outbox WHERE aggregate_id=$1`, id).Scan(&event); err != nil {
		t.Fatal(err)
	}
	return event
}

type retentionRollback struct{ base *postgres.TxManager }

var errRetentionRollback = errors.New("retention rollback fixture")

func (t retentionRollback) WithinTransaction(
	ctx context.Context,
	fn func(context.Context) error,
) error {
	return t.base.WithinTransaction(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		return errRetentionRollback
	})
}

func TestContentRetentionRollbackAndLockedRows(t *testing.T) {
	f, ctx := newRetentionFixture(t)
	old := f.now.Add(-retention.Period - time.Hour)
	id := f.seed(t, ctx, &old, false, old)
	f.retry(t, ctx, "expired", old)
	stats, err := retention.NewService(f.repo, retentionRollback{base: f.tx}).Batch(ctx, f.now)
	if !errors.Is(err, errRetentionRollback) || stats != (retention.Stats{}) {
		t.Fatal(stats, err)
	}
	var count int
	if err = f.pool.QueryRow(
		ctx,
		`SELECT (SELECT count(*) FROM content.outbox WHERE aggregate_id=$1)+(SELECT count(*) FROM content.item_tombstones WHERE item_id=$1)+(SELECT count(*) FROM content.processing_retry_receipts WHERE owner_id=$2)`,
		id,
		f.owner,
	).Scan(&count); err != nil ||
		count != 3 {
		t.Fatal("partial retention commit", count, err)
	}
	locked, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback(context.Background()) }()
	for _, query := range []string{
		`SELECT 1 FROM content.outbox WHERE aggregate_id=$1 FOR UPDATE`,
		`SELECT 1 FROM content.item_tombstones WHERE item_id=$1 FOR UPDATE`,
	} {
		if _, err = locked.Exec(ctx, query, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = locked.Exec(
		ctx,
		`SELECT 1 FROM content.processing_retry_receipts WHERE owner_id=$1 FOR UPDATE`,
		f.owner,
	); err != nil {
		t.Fatal(err)
	}

	stats, err = retention.NewService(f.repo, f.tx).Batch(ctx, f.now)
	if err != nil || stats != (retention.Stats{}) {
		t.Fatal("cleanup waited for or removed locked rows", stats, err)
	}
	if _, err = locked.Exec(
		ctx,
		`UPDATE content.processing_retry_receipts SET expires_at=$2 WHERE owner_id=$1`,
		f.owner,
		f.now.Add(time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if err = locked.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	stats, err = retention.NewService(f.repo, f.tx).Batch(ctx, f.now)
	if err != nil || stats != (retention.Stats{
		Published:  1,
		Tombstones: 1,
	}) {
		t.Fatal("refreshed Retry receipt expired", stats, err)
	}
}

func TestContentRetentionBatchesAreBounded(t *testing.T) {
	f, ctx := newRetentionFixture(t)
	old := f.now.Add(-retention.Period - time.Hour)
	id := uuid.New()
	f.ids = append(f.ids, id)
	if _, err := f.pool.Exec(
		ctx,
		`
			INSERT INTO content.outbox (
				event_id, event_type, aggregate_id, event_version, payload, created_at,
				next_attempt_at, published_at
			)
			SELECT gen_random_uuid(), 'content.item.deleted.v1', $1, n, '{}', $2, $2, $2
			FROM generate_series(1, 103) n
		`,
		id,
		old,
	); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{100, 3, 0} {
		stats, err := retention.NewService(f.repo, f.tx).Batch(ctx, f.now)
		if err != nil || stats.Published != want {
			t.Fatal(stats, want, err)
		}
	}
}
