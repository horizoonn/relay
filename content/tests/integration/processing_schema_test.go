//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func processingSchemaTx(t *testing.T) (pgx.Tx, context.Context) {
	t.Helper()
	pool, ctx := testPool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(cleanupCtx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback schema fixture: %v", err)
		}
	})
	return tx, ctx
}

func insertProcessingSchemaItem(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	sourceType string,
) uuid.UUID {
	t.Helper()
	id, owner := uuid.New(), uuid.New()
	now := time.Now().UTC()
	var originalURL, normalizedURL, hash, text any
	if sourceType == "url" {
		url := "https://example.com/" + id.String()
		sum := sha256.Sum256([]byte(url))
		originalURL, normalizedURL, hash = url, url, sum[:]
	} else {
		text = "existing text"
	}
	const query = `
		INSERT INTO content.items (
			id, owner_id, source_type, original_url, normalized_url, normalized_url_hash,
			source_text, review_status, created_at, updated_at, last_captured_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'none', $8, $8, $8)
	`
	if _, err := tx.Exec(ctx, query, id, owner, sourceType, originalURL, normalizedURL, hash, text, now); err != nil {
		t.Fatal(err)
	}
	return id
}

func expectProcessingSchemaConstraint(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	code, constraint, query string,
	args ...any,
) {
	t.Helper()
	nested, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rollbackErr := nested.Rollback(ctx); rollbackErr != nil {
			t.Errorf("rollback constraint savepoint: %v", rollbackErr)
		}
	}()
	_, err = nested.Exec(ctx, query, args...)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.ConstraintName != constraint {
		t.Fatalf("want %s %s, got %v", code, constraint, err)
	}
}

func insertPendingProcessingSchema(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	itemID, runID uuid.UUID,
	generation int64,
) {
	t.Helper()
	const query = `
		INSERT INTO content.item_processing (item_id, run_id, generation, state, requested_at)
		VALUES ($1, $2, $3, 'pending', $4)
	`
	if _, err := tx.Exec(ctx, query, itemID, runID, generation, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func insertAcceptedProcessingSchema(
	t *testing.T,
	ctx context.Context,
	tx pgx.Tx,
	itemID, runID uuid.UUID,
) {
	t.Helper()
	const query = `
		INSERT INTO content.item_enrichments (
			item_id, run_id, generation, result_id, title, metadata_available, body_available,
			text_truncated, extractor_version, processed_at
		)
		VALUES ($1, $2, 1, $3, 'Useful title', true, false, false, 'readeck/2.1.2', $4)
	`
	if _, err := tx.Exec(ctx, query, itemID, runID, uuid.New(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessingSchemaDoesNotCreateIntent(t *testing.T) {
	tx, ctx := processingSchemaTx(t)
	for _, source := range []string{"url", "text"} {
		t.Run(source, func(t *testing.T) {
			itemID := insertProcessingSchemaItem(t, ctx, tx, source)
			var version, intents, events int64
			const query = `
				SELECT event_version,
					(SELECT count(*) FROM content.item_processing WHERE item_id = $1),
					(SELECT count(*) FROM content.outbox WHERE aggregate_id = $1)
				FROM content.items WHERE id = $1
			`
			if err := tx.QueryRow(ctx, query, itemID).Scan(&version, &intents, &events); err != nil {
				t.Fatal(err)
			}
			if version != 0 || intents != 0 || events != 0 {
				t.Fatalf("unexpected automatic processing: version=%d intents=%d events=%d", version, intents, events)
			}
			expectProcessingSchemaConstraint(t, ctx, tx, "23514", "items_event_version_chk",
				`UPDATE content.items SET event_version=-1 WHERE id=$1`, itemID)
		})
	}
}

func TestProcessingStateConstraints(t *testing.T) {
	tx, ctx := processingSchemaTx(t)
	itemID, runID := insertProcessingSchemaItem(t, ctx, tx, "url"), uuid.New()
	insertPendingProcessingSchema(t, ctx, tx, itemID, runID, 1)
	t.Run("positive generation", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_generation_chk",
			`UPDATE content.item_processing SET generation=0 WHERE item_id=$1`, itemID)
	})
	t.Run("pending has no active attempt", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_state_shape_chk",
			`UPDATE content.item_processing SET attempt_no=1 WHERE item_id=$1`, itemID)
	})
	t.Run("run identity is unique", func(t *testing.T) {
		other := insertProcessingSchemaItem(t, ctx, tx, "url")
		expectProcessingSchemaConstraint(t, ctx, tx, "23505", "item_processing_run_id_key",
			`
				INSERT INTO content.item_processing (item_id, run_id, generation, state, requested_at)
				VALUES ($1, $2, 1, 'pending', $3)
			`, other, runID, time.Now().UTC())
	})
	if _, err := tx.Exec(ctx, `
		UPDATE content.item_processing
		SET state = 'processing',
			attempt_no = 1,
			attempt_token = $2,
			attempt_phase = 'extract',
			started_at = $3
		WHERE item_id = $1
	`, itemID, uuid.New(), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	t.Run("processing requires phase", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_state_shape_chk",
			`UPDATE content.item_processing SET attempt_phase=NULL WHERE item_id=$1`, itemID)
	})
	if _, err := tx.Exec(ctx, `
		UPDATE content.item_processing
		SET state = 'ready',
			attempt_no = 2,
			attempt_token = $2,
			attempt_phase = 'deliver',
			outcome = 'ready',
			result_id = $3,
			result_hash = $4,
			snapshot_decision = 'accepted',
			completed_at = $5
		WHERE item_id = $1
	`, itemID, uuid.New(), uuid.New(), make([]byte, 32), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, set string }{
		{
			name: "terminal outcome cannot be null",
			set:  "outcome=NULL",
		},
		{
			name: "terminal digest cannot be short",
			set:  "result_hash=decode('00','hex')",
		},
		{
			name: "extract attempt cannot apply result",
			set:  "attempt_phase='extract'",
		},
		{
			name: "ready cannot discard snapshot",
			set:  "snapshot_decision='none'",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_state_shape_chk",
				"UPDATE content.item_processing SET "+tc.set+" WHERE item_id=$1", itemID)
		})
	}
	t.Run("duplicate limitation", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_limitations_chk",
			`UPDATE content.item_processing SET limitations=ARRAY['parser_error','parser_error'] WHERE item_id=$1`, itemID)
	})
	t.Run("unknown limitation", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_limitations_chk",
			`UPDATE content.item_processing SET limitations=ARRAY['unknown'] WHERE item_id=$1`, itemID)
	})
	if _, err := tx.Exec(ctx, `
		UPDATE content.item_processing
		SET state = 'failed',
			outcome = 'failed',
			error_code = 'fetch_timeout',
			snapshot_decision = 'retained'
		WHERE item_id = $1
	`, itemID); err != nil {
		t.Fatal(err)
	}
	t.Run("failed requires error", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_processing_state_shape_chk",
			`UPDATE content.item_processing SET error_code=NULL WHERE item_id=$1`, itemID)
	})
}

func TestProcessingSnapshotConstraints(t *testing.T) {
	tx, ctx := processingSchemaTx(t)
	itemID := insertProcessingSchemaItem(t, ctx, tx, "url")
	currentRun, acceptedRun := uuid.New(), uuid.New()
	insertPendingProcessingSchema(t, ctx, tx, itemID, currentRun, 2)
	insertAcceptedProcessingSchema(t, ctx, tx, itemID, acceptedRun)
	var generation int64
	if err := tx.QueryRow(
		ctx,
		`SELECT generation FROM content.item_enrichments WHERE item_id=$1`,
		itemID,
	).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != 1 {
		t.Fatalf("accepted generation=%d, want older generation 1", generation)
	}
	for _, tc := range []struct{ name, set, constraint string }{
		{
			name:       "metadata flag without values",
			set:        "title=NULL",
			constraint: "item_enrichments_coverage_chk",
		},
		{
			name:       "metadata values without flag",
			set:        "metadata_available=false, body_available=true, plain_text='body'",
			constraint: "item_enrichments_coverage_chk",
		},
		{
			name:       "duplicate limitation",
			set:        "limitations=ARRAY['parser_error','parser_error']",
			constraint: "item_enrichments_limitations_chk",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectProcessingSchemaConstraint(t, ctx, tx, "23514", tc.constraint,
				"UPDATE content.item_enrichments SET "+tc.set+" WHERE item_id=$1", itemID)
		})
	}
	t.Run("body flag requires text", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_enrichments_coverage_chk",
			`UPDATE content.item_enrichments SET body_available=true WHERE item_id=$1`, itemID)
	})
	t.Run("snapshot requires useful coverage", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_enrichments_coverage_chk",
			`UPDATE content.item_enrichments SET metadata_available=false WHERE item_id=$1`, itemID)
	})
	if _, err := tx.Exec(
		ctx,
		`UPDATE content.item_enrichments SET title=$2 WHERE item_id=$1`,
		itemID,
		strings.Repeat("я", 512),
	); err != nil {
		t.Fatalf("512-character UTF-8 title rejected: %v", err)
	}
	t.Run("title limit counts characters", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_enrichments_title_size_chk",
			`UPDATE content.item_enrichments SET title=$2 WHERE item_id=$1`, itemID, strings.Repeat("я", 513))
	})
	if _, err := tx.Exec(ctx, `
		UPDATE content.item_enrichments
		SET body_available = true,
			plain_text = $2
		WHERE item_id = $1
	`, itemID, strings.Repeat("я", 131072)); err != nil {
		t.Fatalf("256 KiB UTF-8 text rejected: %v", err)
	}
	t.Run("text limit counts UTF-8 bytes", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_enrichments_text_size_chk",
			`UPDATE content.item_enrichments SET plain_text=$2 WHERE item_id=$1`, itemID, strings.Repeat("я", 131073))
	})
	t.Run("truncation requires limitation", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "item_enrichments_coverage_chk",
			`UPDATE content.item_enrichments SET text_truncated=true WHERE item_id=$1`, itemID)
	})
	if _, err := tx.Exec(ctx, `
		UPDATE content.item_enrichments
		SET text_truncated = true,
			limitations = ARRAY['text_truncated']
		WHERE item_id = $1
	`, itemID); err != nil {
		t.Fatal(err)
	}
}

func TestProcessingDeleteCascadesOnlyPayload(t *testing.T) {
	tx, ctx := processingSchemaTx(t)
	itemID, runID, owner := insertProcessingSchemaItem(t, ctx, tx, "url"), uuid.New(), uuid.New()
	insertPendingProcessingSchema(t, ctx, tx, itemID, runID, 2)
	insertAcceptedProcessingSchema(t, ctx, tx, itemID, uuid.New())
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
		INSERT INTO content.outbox (
			event_id, event_type, aggregate_id, event_version, payload, created_at,
			next_attempt_at
		)
		VALUES ($1, 'content.item.deleted.v1', $2, 1, '{}', $3, $3)
	`, uuid.New(), itemID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(
		ctx,
		`
			INSERT INTO content.processing_retry_receipts (
				owner_id, idempotency_key, item_id, fingerprint_version, request_fingerprint,
				run_id, generation, outcome, http_status, created_at, expires_at
			)
			VALUES ($1, 'retry', $2, 1, $3, $4, 2, 'coalesced', 200, $5, $6)
		`,
		owner,
		itemID,
		make([]byte, 32),
		runID,
		now,
		now.Add(24*time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO content.item_tombstones (item_id, deleted_generation, event_version, deleted_at)
		VALUES ($1, 3, 1, $2)
	`, itemID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM content.items WHERE id=$1`, itemID); err != nil {
		t.Fatal(err)
	}
	var processing, enrichments, events, receipts, tombstones int64
	const query = `
		SELECT
			(SELECT count(*) FROM content.item_processing WHERE item_id = $1),
			(SELECT count(*) FROM content.item_enrichments WHERE item_id = $1),
			(SELECT count(*) FROM content.outbox WHERE aggregate_id = $1),
			(SELECT count(*) FROM content.processing_retry_receipts WHERE item_id = $1),
			(SELECT count(*) FROM content.item_tombstones WHERE item_id = $1)
	`
	if err := tx.QueryRow(ctx, query, itemID).Scan(&processing, &enrichments, &events, &receipts, &tombstones); err != nil {
		t.Fatal(err)
	}
	if processing != 0 || enrichments != 0 || events != 1 || receipts != 1 || tombstones != 1 {
		t.Fatalf(
			"after delete: processing=%d enrichments=%d events=%d receipts=%d tombstones=%d",
			processing,
			enrichments,
			events,
			receipts,
			tombstones,
		)
	}
	t.Run("outbox requires object payload", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "outbox_payload_chk",
			`UPDATE content.outbox SET payload='[]' WHERE aggregate_id=$1`, itemID)
	})
	t.Run("retry receipt requires matching response", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23514", "processing_retry_receipts_result_shape_chk",
			`UPDATE content.processing_retry_receipts SET http_status=202 WHERE item_id=$1`, itemID)
	})
	t.Run("retry key is owner scoped", func(t *testing.T) {
		expectProcessingSchemaConstraint(t, ctx, tx, "23505", "processing_retry_receipts_pkey",
			`
				INSERT INTO content.processing_retry_receipts (
					owner_id, idempotency_key, item_id, fingerprint_version, request_fingerprint,
					created_at, expires_at
				)
				VALUES ($1, 'retry', $2, 1, $3, $4, $5)
			`, owner, itemID, make([]byte, 32), now, now.Add(24*time.Hour))
	})
}
