//go:build component

package component

import (
	"encoding/json/v2"
	"net/http"
	"testing"
	"uuid"

	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"
)

func TestCaptureDeleteProcessingRecordsThroughHTTP(t *testing.T) {
	f := newFixture(t)
	request := `{"source_type":"url","url":"https://example.com/` + uuid.New().String() + `?private=value","keep":true}`
	status, headers, body := f.call(t, f.server, http.MethodPost, "/api/v1/items", request, "application/json", "new-url")
	if status != http.StatusCreated {
		t.Fatal("capture failed", status, string(body))
	}
	var receipt struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if decodeErr := json.Unmarshal(body, &receipt); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	var payload []byte
	var runID uuid.UUID
	var state string
	var generation int64
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT p.run_id,p.generation,p.state,o.payload FROM content.item_processing p JOIN content.outbox o ON o.aggregate_id=p.item_id WHERE p.item_id=$1`,
		receipt.ItemID,
	).Scan(&runID, &generation, &state, &payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	event, err := events.DecodeProcessingRequested(payload)
	if err != nil ||
		event.RunID != runID ||
		event.Generation != generation ||
		generation != 1 ||
		state != "pending" ||
		event.CorrelationID != headers.Get("X-Request-Id") {
		t.Fatal("HTTP capture did not preserve intent/event correlation", event, err)
	}
	status, _, replay := f.call(t, f.replica, http.MethodPost, "/api/v1/items", request, "application/json", "new-url")
	if status != http.StatusCreated || string(replay) != string(body) {
		t.Fatal("replica replay changed receipt", status, string(replay))
	}
	path := "/api/v1/items/" + receipt.ItemID.String()
	status, _, _ = f.call(t, f.foreign, http.MethodDelete, path, "", "", "")
	if status != http.StatusNotFound {
		t.Fatal("foreign delete accepted", status)
	}
	var count int64
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
		receipt.ItemID,
	).Scan(&count); scanErr != nil ||
		count != 1 {
		t.Fatal("replay/foreign access had effects", scanErr)
	}
	status, deleteHeaders, deletedBody := f.call(t, f.server, http.MethodDelete, path, "", "", "")
	if status != http.StatusNoContent || len(deletedBody) != 0 {
		t.Fatal("delete failed", status, string(deletedBody))
	}
	var boundary, version int64
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT t.deleted_generation,t.event_version,o.payload FROM content.item_tombstones t JOIN content.outbox o ON o.aggregate_id=t.item_id AND o.event_type=$2 WHERE t.item_id=$1`,
		receipt.ItemID,
		events.ItemDeletedType,
	).Scan(&boundary, &version, &payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	deleted, err := events.DecodeItemDeleted(payload)
	if err != nil ||
		boundary != 2 ||
		version != 2 ||
		deleted.DeletedGeneration != boundary ||
		deleted.ItemVersion != version ||
		deleted.CorrelationID != deleteHeaders.Get("X-Request-Id") {
		t.Fatal("bad HTTP deletion boundary", deleted, err)
	}
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT (SELECT count(*) FROM content.items WHERE id=$1)+(SELECT count(*) FROM content.item_processing WHERE item_id=$1)+(SELECT count(*) FROM content.item_enrichments WHERE item_id=$1)`,
		receipt.ItemID,
	).Scan(&count); scanErr != nil ||
		count != 0 {
		t.Fatal("private data survived delete", count, scanErr)
	}
	status, _, _ = f.call(t, f.server, http.MethodDelete, path, "", "", "")
	if status != http.StatusNotFound {
		t.Fatal("repeat delete changed HTTP behavior", status)
	}
	status, _, replay = f.call(t, f.server, http.MethodPost, "/api/v1/items", request, "application/json", "new-url")
	if status != http.StatusCreated || string(replay) != string(body) {
		t.Fatal("deleted capture receipt did not replay", status)
	}
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT count(*) FROM content.outbox WHERE aggregate_id=$1`,
		receipt.ItemID,
	).Scan(&count); scanErr != nil ||
		count != 2 {
		t.Fatal("repeat revived processing or removed original request", scanErr)
	}
}

func TestTextCaptureDeleteDoesNotRequestExtraction(t *testing.T) {
	f := newFixture(t)
	status, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"text","text":"keep original text"}`,
		"application/json",
		"text",
	)
	if status != http.StatusCreated {
		t.Fatal("text capture failed", status, string(body))
	}
	var receipt struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if decodeErr := json.Unmarshal(body, &receipt); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	var count int64
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT (SELECT count(*) FROM content.item_processing WHERE item_id=$1)+(SELECT count(*) FROM content.outbox WHERE aggregate_id=$1)`,
		receipt.ItemID,
	).Scan(&count); scanErr != nil ||
		count != 0 {
		t.Fatal("text extraction requested", scanErr)
	}
	status, _, _ = f.call(t, f.server, http.MethodDelete, "/api/v1/items/"+receipt.ItemID.String(), "", "", "")
	if status != http.StatusNoContent {
		t.Fatal("text deletion failed", status)
	}
	var payload []byte
	if scanErr := f.pool.QueryRow(
		f.ctx,
		`SELECT payload FROM content.outbox WHERE aggregate_id=$1`,
		receipt.ItemID,
	).Scan(&payload); scanErr != nil {
		t.Fatal(scanErr)
	}
	deleted, err := events.DecodeItemDeleted(payload)
	if err != nil || deleted.DeletedGeneration != 1 || deleted.ItemVersion != 1 {
		t.Fatal("text deletion boundary wrong", deleted, err)
	}
}
