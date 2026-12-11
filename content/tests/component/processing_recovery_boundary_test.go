//go:build component && workflow

package component

import (
	"encoding/json/v2"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/horizoonn/relay/platform/pkg/postgres"

	"github.com/horizoonn/relay/content/internal/client/kafka"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
)

func TestCaptureProcessingRepublishRecoveryBoundary(t *testing.T) {
	binary := buildProcessingWorker(t)
	f := newFixture(t)
	dsn, brokers := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL"), os.Getenv("RELAY_PROCESSING_TEST_KAFKA_BROKERS")
	if dsn == "" || brokers == "" {
		t.Fatal("workflow requires both isolated databases and Kafka")
	}
	pool, err := pgxpool.New(f.ctx, dsn)
	if err != nil {
		t.Fatal("invalid Processing test database")
	}
	t.Cleanup(pool.Close)
	tx := postgres.NewTxManager(f.pool)
	repo := newTestRepository(tx.Executor)
	address, token := serveWorkerContent(t, f, repo, tx)
	status, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"url","url":"http://127.0.0.1/`+uuid.New().String()+`"}`,
		"application/json",
		"recovery-boundary",
	)
	if status != http.StatusCreated {
		t.Fatal("Capture failed", status)
	}
	var captured struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if err = json.Unmarshal(body, &captured); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanProcessingWorker(t, pool, captured.ItemID) })
	if _, err = f.pool.Exec(f.ctx, `DELETE FROM content.outbox WHERE aggregate_id=$1`, captured.ItemID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(
		f.ctx,
		`UPDATE content.item_processing SET requested_at=now()-interval '6 minutes' WHERE item_id=$1`,
		captured.ItemID,
	); err != nil {
		t.Fatal(err)
	}
	count, err := republish.NewService(repo, tx).Batch(f.ctx, time.Now().UTC())
	if err != nil || count != 1 {
		t.Fatal("lost notification was not republished", count, err)
	}
	stopIngestion := startProcessingWorker(t, binary, dsn, brokers, address, token, "PROCESSING_WORKERS_ENABLED=false")
	publisher, err := kafka.NewPublisher(strings.Split(brokers, ","))
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	if err = outbox.NewService(repo, publisher).PublishBatch(f.ctx); err != nil {
		t.Fatal(err)
	}
	waitWorkerBoundary(t, f.ctx, func() bool {
		var runs int
		queryErr := pool.QueryRow(f.ctx, `SELECT count(*) FROM processing.runs WHERE item_id=$1`, captured.ItemID).Scan(&runs)
		return queryErr == nil && runs == 1
	})
	waitWorkerCommit(t, f.ctx, brokers, captured.ItemID)
	stopIngestion()
	var runID uuid.UUID
	if err = pool.QueryRow(
		f.ctx,
		`SELECT run_id FROM processing.runs WHERE item_id=$1`,
		captured.ItemID,
	).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(
		f.ctx,
		`DELETE FROM processing.river_job WHERE id IN (SELECT extract_job_id FROM processing.runs WHERE run_id=$1)`,
		runID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(
		f.ctx,
		`UPDATE processing.runs SET created_at=now()-interval '3 minutes' WHERE run_id=$1`,
		runID,
	); err != nil {
		t.Fatal(err)
	}
	startProcessingWorker(t, binary, dsn, brokers, address, token, "PROCESSING_RECONCILIATION_ENABLED=true")
	waitWorkerBoundary(t, f.ctx, func() bool {
		status, _, body = f.call(t, f.server, http.MethodGet, "/api/v1/items/"+captured.ItemID.String(), "", "", "")
		return status == http.StatusOK && strings.Contains(string(body), `"error_code":"blocked_destination"`)
	})
	waitWorkerBoundary(t, f.ctx, func() bool {
		var state string
		var payloads, fetches, deliveries, jobs int
		queryErr := pool.QueryRow(
			f.ctx,
			`SELECT state,fetch_attempts,delivery_attempts,(SELECT count(*) FROM processing.results WHERE run_id=r.run_id),(SELECT count(*) FROM processing.river_job WHERE id IN (r.extract_job_id,r.delivery_job_id) AND state='completed') FROM processing.runs r WHERE run_id=$1`,
			runID,
		).Scan(&state, &fetches, &deliveries, &payloads, &jobs)
		return queryErr == nil && state == "completed" && fetches == 1 && deliveries == 1 && payloads == 0 && jobs == 2
	})
}
