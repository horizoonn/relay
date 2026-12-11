//go:build component && workflow && publicfetch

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
	"github.com/horizoonn/relay/content/internal/usecase/retention"
)

func TestCaptureProcessingReadyBoundary(t *testing.T) {
	binary := buildProcessingWorker(t)
	f := newFixture(t)
	dsn, brokers := os.Getenv("RELAY_PROCESSING_TEST_DATABASE_URL"), os.Getenv("RELAY_PROCESSING_TEST_KAFKA_BROKERS")
	if dsn == "" || brokers == "" {
		t.Fatal("public workflow requires isolated Processing DB and Kafka")
	}
	pool, err := pgxpool.New(f.ctx, dsn)
	if err != nil {
		t.Fatal("invalid Processing test database")
	}
	t.Cleanup(pool.Close)
	tx := postgres.NewTxManager(f.pool)
	repo := newTestRepository(tx.Executor)
	address, token := serveWorkerContent(t, f, repo, tx)
	const source = "https://go.dev/doc/effective_go"
	status, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"url","url":"`+source+`"}`,
		"application/json",
		"ready-boundary",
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
	startProcessingWorker(t, binary, dsn, brokers, address, token)
	publisher, err := kafka.NewPublisher(strings.Split(brokers, ","))
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	if err = outbox.NewService(repo, publisher).PublishBatch(f.ctx); err != nil {
		t.Fatal(err)
	}
	var observed struct {
		ID     uuid.UUID `json:"id"`
		Source struct {
			URL string `json:"url"`
		} `json:"source"`
		Processing struct {
			State     string `json:"state"`
			ErrorCode string `json:"error_code"`
		} `json:"processing"`
		Enrichment *struct {
			ResultID uuid.UUID `json:"result_id"`
			Metadata struct {
				Title string `json:"title"`
			} `json:"metadata"`
			PlainText string `json:"plain_text"`
		} `json:"enrichment"`
	}
	waitWorkerBoundary(t, f.ctx, func() bool {
		status, _, body = f.call(t, f.server, http.MethodGet, "/api/v1/items/"+captured.ItemID.String(), "", "", "")
		if err = json.Unmarshal(body, &observed); err != nil {
			t.Fatal(err)
		}
		if observed.Processing.State == "failed" {
			t.Fatal("public fetch workflow failed", observed.Processing.ErrorCode)
		}
		return status == http.StatusOK && observed.Processing.State == "ready"
	})
	if observed.ID != captured.ItemID ||
		observed.Source.URL != source ||
		observed.Enrichment == nil ||
		observed.Enrichment.ResultID == uuid.Nil() ||
		!strings.Contains(observed.Enrichment.Metadata.Title, "Effective Go") ||
		!strings.Contains(
			strings.ToLower(observed.Enrichment.PlainText),
			"goroutines",
		) {
		t.Fatal("ready snapshot does not contain the public article")
	}
	acceptedID := observed.Enrichment.ResultID
	searchStatus, _, searchBody := f.call(t, f.server, http.MethodGet, "/api/v1/items/search?q=goroutines", "", "", "")
	if searchStatus != http.StatusOK || !strings.Contains(string(searchBody), captured.ItemID.String()) {
		t.Fatal("accepted body missing from Search", searchStatus)
	}
	foreignStatus, _, foreignBody := f.call(t, f.foreign, http.MethodGet, "/api/v1/items/search?q=goroutines", "", "", "")
	if foreignStatus != http.StatusOK || strings.Contains(string(foreignBody), captured.ItemID.String()) {
		t.Fatal("foreign owner can search accepted snapshot", foreignStatus)
	}
	waitWorkerBoundary(t, f.ctx, func() bool {
		var state, outcome string
		var payloads, jobs, fetches, deliveries int
		queryErr := pool.QueryRow(f.ctx, `SELECT state,result_outcome,fetch_attempts,delivery_attempts,
  (SELECT count(*) FROM processing.results WHERE run_id=r.run_id),
  (SELECT count(*) FROM processing.river_job WHERE id IN(r.extract_job_id,r.delivery_job_id) AND state='completed')
  FROM processing.runs r WHERE item_id=$1`, captured.ItemID).Scan(&state, &outcome, &fetches, &deliveries, &payloads, &jobs)
		return queryErr == nil &&
			state == "completed" &&
			outcome == "ready" &&
			fetches == 1 &&
			deliveries == 1 &&
			payloads == 0 &&
			jobs == 2
	})
	waitWorkerCommit(t, f.ctx, brokers, captured.ItemID)
	if _, err = f.pool.Exec(
		f.ctx,
		`UPDATE content.outbox SET published_at=now()-interval '31 days' WHERE aggregate_id=$1 AND published_at IS NOT NULL`,
		captured.ItemID,
	); err != nil {
		t.Fatal(err)
	}
	stats, err := retention.NewService(repo, tx).Batch(f.ctx, time.Now().UTC())
	if err != nil || stats.Published < 1 {
		t.Fatal("published history not expired", stats, err)
	}
	status, _, body = f.call(t, f.server, http.MethodGet, "/api/v1/items/"+captured.ItemID.String(), "", "", "")
	if err = json.Unmarshal(body, &observed); err != nil ||
		status != http.StatusOK ||
		observed.Processing.State != "ready" ||
		observed.Enrichment == nil ||
		observed.Enrichment.ResultID != acceptedID {
		t.Fatal("retention changed current accepted snapshot", status, err)
	}
}
