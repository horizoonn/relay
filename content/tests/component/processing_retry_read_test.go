//go:build component

package component

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"testing"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
)

func seedReadResult(
	t *testing.T,
	f *fixture,
	itemID uuid.UUID,
	failed bool,
	previous *domain.EnrichmentSnapshot,
) *domain.EnrichmentSnapshot {
	t.Helper()
	manager := postgres.NewTxManager(f.pool)
	repo := newTestRepository(manager.Executor)
	err := manager.WithinTransaction(f.ctx, func(ctx context.Context) error {
		if _, err := repo.GetForUpdate(ctx, f.owner, itemID); err != nil {
			return err
		}
		intent, err := repo.GetProcessingIntentForUpdate(ctx, itemID)
		if err != nil {
			return err
		}
		state := intent.State()
		now := time.Now().UTC()
		attempt := domain.ProcessingAttempt{
			ItemID:     itemID,
			RunID:      state.RunID,
			Generation: state.Generation,
			Number:     1,
			Token:      uuid.New(),
			Phase:      domain.ProcessingDeliver,
		}
		if _, err = intent.Begin(attempt, now); err != nil {
			return err
		}
		result := domain.ProcessingResult{
			Outcome:   domain.ProcessingOutcomeReady,
			Metadata:  domain.EnrichmentMetadata{Title: "Extracted article"},
			PlainText: "Accepted article body",
			Coverage: domain.EnrichmentCoverage{
				MetadataAvailable: true,
				BodyAvailable:     true,
			},
			Limitations:      []domain.ProcessingLimitation{domain.LimitationParserError},
			ExtractorVersion: "test-v1",
		}
		if failed {
			result = domain.ProcessingResult{
				Outcome:          domain.ProcessingOutcomeFailed,
				ErrorCode:        domain.ProcessingErrorFetchTimeout,
				ExtractorVersion: "test-v1",
			}
		}
		completion := domain.ProcessingCompletion{
			Attempt:  attempt,
			ResultID: uuid.New(),
			Result:   result,
		}
		if _, err = intent.ApplyResult(completion, previous, now); err != nil {
			return err
		}
		if intent.State().SnapshotDecision == domain.SnapshotAccepted {
			snapshot, snapshotErr := domain.NewEnrichmentSnapshot(
				itemID,
				state.RunID,
				state.Generation,
				completion.ResultID,
				result,
				now,
			)
			if snapshotErr != nil {
				return snapshotErr
			}
			if err = repo.SaveEnrichmentSnapshot(ctx, snapshot); err != nil {
				return err
			}
		}
		return repo.UpdateProcessingIntent(ctx, intent)
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := repo.GetEnrichmentSnapshot(f.ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	return &snapshot
}

func TestProcessingReadRetryAndRetentionThroughHTTP(t *testing.T) {
	f := newFixture(t)
	status, _, body := f.call(
		t,
		f.server,
		http.MethodPost,
		"/api/v1/items",
		`{"source_type":"url","url":"https://example.com/`+uuid.New().String()+`","keep":true,"later":true}`,
		"application/json",
		"capture",
	)
	if status != http.StatusCreated {
		t.Fatal(status, string(body))
	}
	var capture struct {
		ItemID uuid.UUID `json:"item_id"`
	}
	if err := json.Unmarshal(body, &capture); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/items/" + capture.ItemID.String()
	retryPath := path + "/processing/retry"
	retry := func(key string, want int) (uuid.UUID, int64, string) {
		t.Helper()
		retryStatus, headers, response := f.call(t, f.replica, http.MethodPost, retryPath, "", "", key)
		if retryStatus != want || headers.Get("X-Request-Id") == "" {
			t.Fatal(retryStatus, string(response))
		}
		var receipt struct {
			RunID      uuid.UUID `json:"run_id"`
			Generation int64     `json:"generation"`
			Outcome    string    `json:"outcome"`
		}
		if err := json.Unmarshal(response, &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt.RunID, receipt.Generation, receipt.Outcome
	}
	currentRun, generation, outcome := retry("active", http.StatusOK)
	if currentRun == uuid.Nil() || generation != 1 || outcome != "coalesced" {
		t.Fatal(currentRun, generation, outcome)
	}
	snapshot := seedReadResult(t, f, capture.ItemID, false, nil)
	status, _, beforeBody := f.call(t, f.server, http.MethodGet, path, "", "", "")
	if status != http.StatusOK {
		t.Fatal(status, string(beforeBody))
	}
	var before contentapi.Item
	if err := json.Unmarshal(beforeBody, &before); err != nil {
		t.Fatal(err)
	}
	currentRun, generation, outcome = retry("new", http.StatusAccepted)
	if currentRun == snapshot.RunID || generation != 2 || outcome != "started" {
		t.Fatal(currentRun, generation, outcome)
	}
	checkReads := func(wantState string) {
		t.Helper()
		readStatus, _, response := f.call(t, f.server, http.MethodGet, path, "", "", "")
		if readStatus != http.StatusOK {
			t.Fatal(readStatus, string(response))
		}
		var detail contentapi.Item
		if err := json.Unmarshal(response, &detail); err != nil {
			t.Fatal(err)
		}
		processing, hasProcessing := detail.Processing.Get()
		accepted, hasAccepted := detail.Enrichment.Get()
		text, hasText := accepted.PlainText.Get()
		if !hasProcessing ||
			!hasAccepted ||
			string(processing.State) != wantState ||
			uuid.UUID(processing.RunID) != currentRun ||
			processing.Generation != 2 ||
			accepted.Generation != 1 ||
			uuid.UUID(accepted.RunID) != snapshot.RunID ||
			!hasText ||
			text != snapshot.Result.PlainText ||
			detail.LastCapturedAt != before.LastCapturedAt ||
			detail.UpdatedAt != before.UpdatedAt ||
			!detail.Keep ||
			detail.ReviewStatus != contentapi.ReviewStatusLater {
			t.Fatal("detail lost state/snapshot/user fields", detail)
		}
		for _, surface := range []string{"recent", "library", "later", "search?q=Extracted"} {
			readStatus, _, response = f.call(t, f.server, http.MethodGet, "/api/v1/items/"+surface, "", "", "")
			if readStatus != http.StatusOK {
				t.Fatal(readStatus, string(response))
			}
			var page contentapi.ItemPage
			if err := json.Unmarshal(response, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 1 {
				t.Fatal("missing card", surface, page)
			}
			card := page.Items[0]
			run, okRun := card.Processing.Get()
			enrichment, okSnapshot := card.Enrichment.Get()
			if !okRun || !okSnapshot || string(run.State) != wantState || run.Generation != 2 || enrichment.Generation != 1 {
				t.Fatal("card conflated current and accepted generations", card)
			}
			var raw map[string]any
			if err := json.Unmarshal(response, &raw); err != nil {
				t.Fatal(err)
			}
			if _, hasBody := raw["items"].([]any)[0].(map[string]any)["enrichment"].(map[string]any)["plain_text"]; hasBody {
				t.Fatal("body leaked into list")
			}
		}
	}
	checkReads("pending")
	seedReadResult(t, f, capture.ItemID, true, snapshot)
	checkReads("failed")
	replayRun, replayGeneration, replayOutcome := retry("new", http.StatusAccepted)
	if replayRun != currentRun || replayGeneration != 2 || replayOutcome != "started" {
		t.Fatal("receipt changed after failure")
	}
	status, _, _ = f.call(t, f.foreign, http.MethodPost, retryPath, "", "", "new")
	if status != http.StatusNotFound {
		t.Fatal("foreign owner accessed Retry receipt", status)
	}
	status, _, _ = f.call(t, f.server, http.MethodDelete, path, "", "", "")
	if status != http.StatusNoContent {
		t.Fatal(status)
	}
	status, _, _ = f.call(t, f.server, http.MethodPost, retryPath, "", "", "new")
	if status != http.StatusNotFound {
		t.Fatal("deleted Item replayed receipt", status)
	}
}
