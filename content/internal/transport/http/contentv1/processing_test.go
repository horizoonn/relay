package contentv1

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"testing"
	"uuid"

	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func TestProcessingRetryContractAndSecurity(t *testing.T) {
	t.Parallel()
	fixture := newRouteFixture(t)
	source, err := domain.NewURLSource("https://example.com/legacy")
	if err != nil {
		t.Fatal(err)
	}
	value, err := domain.NewItem(routeItemID, routeOwnerID, source, fixture.store.item.CreatedAt())
	if err != nil {
		t.Fatal(err)
	}
	fixture.store.item = value
	path := "/api/v1/items/" + routeItemID.String() + "/processing/retry"
	for _, tt := range []struct {
		name string
		key  string
		csrf bool
		want int
		body string
	}{
		{
			name: "legacy URL has no intent",
			key:  "retry-1",
			csrf: true,
			want: http.StatusConflict,
			body: "",
		},
		{
			name: "mandatory idempotency key",
			key:  "",
			csrf: true,
			want: http.StatusBadRequest,
			body: "",
		},
		{
			name: "mandatory CSRF",
			key:  "retry-1",
			csrf: false,
			want: http.StatusForbidden,
			body: "",
		},
		{
			name: "body rejected",
			key:  "retry-1",
			csrf: true,
			want: http.StatusBadRequest,
			body: "{}",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := routeRequest(http.MethodPost, path, tt.body, "")
			if tt.key != "" {
				req.Header.Set("Idempotency-Key", tt.key)
			}
			if !tt.csrf {
				req.Header.Del("X-CSRF-Token")
			}
			response := routeResponse(t, fixture.server, req)
			if response.Code != tt.want {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if tt.want == http.StatusConflict {
				var problem contentapi.Problem
				if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
					t.Fatal(err)
				}
				if problem.Code != contentapi.ProblemCodePROCESSINGNOTINITIALIZED ||
					problem.Status != response.Code ||
					problem.RequestID != response.Header().Get("X-Request-Id") {
					t.Fatal("Retry response did not satisfy Problem contract")
				}
			}
		})
	}
}

type retryRouteStore struct {
	routeProcessingStore
	intent   domain.ProcessingIntent
	receipts map[string]domain.ProcessingRetryReceipt
}

func (s *retryRouteStore) GetProcessingIntentForUpdate(
	context.Context,
	uuid.UUID,
) (domain.ProcessingIntent, error) {
	return s.intent, nil
}

func (s *retryRouteStore) UpdateProcessingIntent(
	_ context.Context,
	intent domain.ProcessingIntent,
) error {
	s.intent = intent
	return nil
}

func (s *retryRouteStore) ClaimProcessingRetry(
	_ context.Context,
	claim usecase.ProcessingRetryClaim,
) (domain.ProcessingRetryReceipt, bool, error) {
	receipt, exists := s.receipts[claim.Key]
	return receipt, !exists, nil
}

func (s *retryRouteStore) CompleteProcessingRetry(
	_ context.Context,
	_ uuid.UUID,
	key string,
	receipt domain.ProcessingRetryReceipt,
) error {
	s.receipts[key] = receipt
	return nil
}

func TestProcessingRetryHTTPReceipts(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t)
	now := f.store.item.CreatedAt()
	source, err := domain.NewURLSource("https://example.com/article")
	if err != nil {
		t.Fatal(err)
	}
	f.store.item, err = domain.NewItem(routeItemID, routeOwnerID, source, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := domain.NewProcessingIntent(routeItemID, uuid.New(), now)
	if err != nil {
		t.Fatal(err)
	}
	store := &retryRouteStore{
		intent:   intent,
		receipts: make(map[string]domain.ProcessingRetryReceipt),
	}
	handler := testHandler(t)
	handler.processing = processing.NewService(f.store, store, routeTx{})
	server, err := NewServer(handler, fakeVerifier{
		owner: routeOwnerID,
		token: "access",
		csrf:  testCSRF,
	}, testOrigin, unlimitedLimiter{})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/items/" + routeItemID.String() + "/processing/retry"
	call := func(key string, want int) domain.ProcessingRetryReceipt {
		t.Helper()
		request := routeRequest(http.MethodPost, path, "", "")
		request.Header.Set("Idempotency-Key", key)
		response := routeResponse(t, server, request)
		if response.Code != want || response.Header().Get("X-Request-Id") == "" {
			t.Fatal(response.Code, response.Body.String())
		}
		var body struct {
			ItemID     uuid.UUID                     `json:"item_id"`
			RunID      uuid.UUID                     `json:"run_id"`
			Generation int64                         `json:"generation"`
			Outcome    domain.ProcessingRetryOutcome `json:"outcome"`
		}
		if decodeErr := json.Unmarshal(response.Body.Bytes(), &body); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if body.ItemID != routeItemID || body.RunID == uuid.Nil() || body.Generation <= 0 {
			t.Fatal(body)
		}
		return domain.ProcessingRetryReceipt{
			ItemID:     body.ItemID,
			RunID:      body.RunID,
			Generation: body.Generation,
			Outcome:    body.Outcome,
		}
	}
	first := call("active", http.StatusOK)
	if first.Outcome != domain.ProcessingRetryCoalesced || first.RunID != intent.State().RunID || first.Generation != 1 {
		t.Fatal(first)
	}
	attempt := domain.ProcessingAttempt{
		ItemID:     routeItemID,
		RunID:      first.RunID,
		Generation: 1,
		Number:     1,
		Token:      uuid.New(),
		Phase:      domain.ProcessingDeliver,
	}
	if _, err = store.intent.Begin(attempt, now); err != nil {
		t.Fatal(err)
	}
	result := domain.ProcessingResult{
		Outcome:          domain.ProcessingOutcomeFailed,
		ErrorCode:        domain.ProcessingErrorFetchTimeout,
		ExtractorVersion: "test-v1",
	}
	if _, err = store.intent.ApplyResult(domain.ProcessingCompletion{
		Attempt:  attempt,
		ResultID: uuid.New(),
		Result:   result,
	}, nil, now); err != nil {
		t.Fatal(err)
	}
	if replay := call("active", http.StatusOK); replay != first {
		t.Fatal("coalesced receipt changed after terminal", replay)
	}
	started := call("new", http.StatusAccepted)
	if started.Outcome != domain.ProcessingRetryStarted || started.RunID == first.RunID || started.Generation != 2 {
		t.Fatal(started)
	}
	if replay := call("new", http.StatusAccepted); replay != started {
		t.Fatal("started receipt not replayed", replay)
	}
	if coalesced := call("next", http.StatusOK); coalesced.RunID != started.RunID ||
		coalesced.Generation != 2 ||
		coalesced.Outcome != domain.ProcessingRetryCoalesced {
		t.Fatal(coalesced)
	}
}
