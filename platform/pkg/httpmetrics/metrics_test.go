package httpmetrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
)

func TestHTTPMetricsUseOperationAndExcludeStreamLatency(t *testing.T) {
	registry := prometheus.NewRegistry()
	handler := httpmiddleware.AccessLogWithObserver(zap.NewNop(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/private/item":
			httpmiddleware.SetOperation(r.Context(), "GetItem")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/stream":
			httpmiddleware.SetOperation(r.Context(), "StreamEvents")
			w.Header().Set("Content-Type", "text/event-stream")
		}
	}), Register(registry))
	for _, path := range []string{"/private/item?token=private", "/stream", "/readyz"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	}
	response := httptest.NewRecorder()
	Handler(registry).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	body := response.Body.String()
	for _, want := range []string{
		`relay_http_requests_total{operation="GetItem",status="429"} 1`,
		`relay_http_requests_total{operation="StreamEvents",status="200"} 1`,
		`relay_http_request_duration_seconds_count{operation="GetItem",status="429"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing sample: %s", want)
		}
	}
	for _, unexpected := range []string{"private", "unknown", `relay_http_request_duration_seconds_count{operation="StreamEvents"`} {
		if strings.Contains(body, unexpected) {
			t.Fatalf("unexpected sample: %s", unexpected)
		}
	}
}
