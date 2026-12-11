package contentv1

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/collection"
	"github.com/horizoonn/relay/content/internal/usecase/search"
)

func TestProcessingReadModelsThroughHTTP(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t)
	currentRun, acceptedRun, resultID := uuid.New(), uuid.New(), uuid.New()
	metadata := domain.EnrichmentMetadata{
		Title:        "Extracted title",
		Description:  "description",
		SiteName:     "site",
		Author:       "author",
		ImageURL:     "https://example.com/image",
		FaviconURL:   "https://example.com/icon",
		CanonicalURL: "https://example.com/canonical",
		PublishedAt:  time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}
	f.store.processing = &usecase.ProcessingView{
		RunID:      currentRun,
		Generation: 2,
		State:      domain.ProcessingPending,
	}
	f.store.enrichment = &usecase.EnrichmentSummary{
		RunID:      acceptedRun,
		Generation: 1,
		ResultID:   resultID,
		Metadata:   metadata,
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		Limitations:      []domain.ProcessingLimitation{domain.LimitationParserError},
		ExtractorVersion: "test-v1",
		ProcessedAt:      f.store.item.CreatedAt(),
	}
	f.store.plainText = strings.Repeat("Accepted body. ", 10000)
	card := usecase.ItemSummary{
		ID:           routeItemID,
		SourceType:   domain.SourceURL,
		ReviewStatus: domain.ReviewNone,
		Processing:   f.store.processing,
		Enrichment:   f.store.enrichment,
	}
	f.reader.page = collection.Page{Items: []usecase.ItemSummary{card}}
	f.search.page = search.Page{Items: []usecase.ItemSummary{card}}
	for _, state := range []domain.ProcessingState{
		domain.ProcessingPending,
		domain.ProcessingInProgress,
		domain.ProcessingFailed,
		domain.ProcessingReady,
	} {
		t.Run(string(state), func(t *testing.T) {
			f.store.processing.State = state
			f.store.processing.Outcome, f.store.processing.ErrorCode, f.store.processing.Limitations = "", "", nil
			if state == domain.ProcessingFailed {
				f.store.processing.Outcome = domain.ProcessingOutcomeFailed
				f.store.processing.ErrorCode = domain.ProcessingErrorFetchTimeout
			}
			if state == domain.ProcessingReady {
				f.store.processing.Outcome = domain.ProcessingOutcomeReady
				f.store.processing.Limitations = []domain.ProcessingLimitation{domain.LimitationBodyRejected}
			}
			for _, path := range []string{
				"/api/v1/items/" + routeItemID.String(),
				"/api/v1/items/recent",
				"/api/v1/items/library",
				"/api/v1/items/later",
				"/api/v1/items/search?q=example",
			} {
				response := routeResponse(t, f.server, routeRequest(http.MethodGet, path, "", ""))
				if response.Code != http.StatusOK {
					t.Fatal(response.Code, response.Body.String())
				}
				var payload map[string]any
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				detail := path == "/api/v1/items/"+routeItemID.String()
				if !detail {
					payload = payload["items"].([]any)[0].(map[string]any)
				}
				processing := payload["processing"].(map[string]any)
				enrichment := payload["enrichment"].(map[string]any)
				if processing["run_id"] != currentRun.String() ||
					processing["generation"] != float64(2) ||
					processing["state"] != string(state) ||
					enrichment["run_id"] != acceptedRun.String() ||
					enrichment["generation"] != float64(1) ||
					enrichment["result_id"] != resultID.String() {
					t.Fatal("current and accepted identity conflated", payload)
				}
				active := state == domain.ProcessingPending || state == domain.ProcessingInProgress
				if active &&
					(processing["outcome"] != nil ||
						processing["error_code"] != nil ||
						len(processing["limitations"].([]any)) != 0) {
					t.Fatal("active state has terminal data", processing)
				}
				if state == domain.ProcessingFailed &&
					(processing["outcome"] != "failed" ||
						processing["error_code"] != "fetch_timeout") {
					t.Fatal(processing)
				}
				if enrichment["metadata"].(map[string]any)["title"] != metadata.Title ||
					enrichment["coverage"].(map[string]any)["body_available"] != true {
					t.Fatal("snapshot metadata lost", enrichment)
				}
				text, hasText := enrichment["plain_text"]
				if detail && text != f.store.plainText {
					t.Fatal("detail lost accepted text")
				}
				if !detail && hasText {
					t.Fatal("card exposes accepted text")
				}
				for _, private := range []string{"attempt_token", "attempt_no", "result_hash", "owner_id"} {
					if strings.Contains(response.Body.String(), private) {
						t.Fatal("private processing fields exposed", private)
					}
				}
			}
		})
	}
	f.store.plainText = ""
	f.store.enrichment.Coverage.BodyAvailable = false
	response := routeResponse(t, f.server, routeRequest(http.MethodGet, "/api/v1/items/"+routeItemID.String(), "", ""))
	if !strings.Contains(response.Body.String(), `"plain_text":null`) {
		t.Fatal("missing body is not null", response.Body.String())
	}
	f.store.processing, f.store.enrichment = nil, nil
	response = routeResponse(t, f.server, routeRequest(http.MethodGet, "/api/v1/items/"+routeItemID.String(), "", ""))
	if response.Code != http.StatusOK ||
		strings.Contains(response.Body.String(), `"processing"`) ||
		strings.Contains(response.Body.String(), `"enrichment"`) {
		t.Fatal("absent projections are not omitted", response.Body.String())
	}
}

func TestPatchPreservesProcessingAndEnrichmentThroughHTTP(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t)
	runID, resultID := uuid.New(), uuid.New()
	f.store.processing = &usecase.ProcessingView{
		RunID:      runID,
		Generation: 1,
		State:      domain.ProcessingReady,
		Outcome:    domain.ProcessingOutcomeReady,
	}
	f.store.enrichment = &usecase.EnrichmentSummary{
		RunID:      runID,
		Generation: 1,
		ResultID:   resultID,
		Metadata:   domain.EnrichmentMetadata{Title: "Extracted article"},
		Coverage: domain.EnrichmentCoverage{
			MetadataAvailable: true,
			BodyAvailable:     true,
		},
		ExtractorVersion: "test-v1",
		ProcessedAt:      f.store.item.CreatedAt(),
	}
	f.store.plainText = "Extracted article body."

	path := "/api/v1/items/" + routeItemID.String()
	response := routeResponse(t, f.server, routeRequest(http.MethodPatch, path, `{"keep":true}`, "application/merge-patch+json"))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["keep"] != true {
		t.Fatalf("keep not updated: %v", payload)
	}
	processingView, ok := payload["processing"].(map[string]any)
	if !ok || processingView["run_id"] != runID.String() || processingView["state"] != string(domain.ProcessingReady) {
		t.Fatalf("PATCH dropped processing projection: %v", payload)
	}
	enrichmentView, ok := payload["enrichment"].(map[string]any)
	if !ok || enrichmentView["result_id"] != resultID.String() || enrichmentView["plain_text"] != f.store.plainText {
		t.Fatalf("PATCH dropped enrichment or plain_text: %v", payload)
	}
}
