package health

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadinessFailureDoesNotExposeDetailsOrFailLiveness(t *testing.T) {
	calls := 0
	handler := NewHandler(func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("readiness must have a deadline")
		}
		return errors.New("private database details")
	}, http.NotFoundHandler())
	for _, tc := range []struct {
		path string
		want int
	}{{
		path: "/healthz",
		want: http.StatusOK,
	}, {
		path: "/readyz",
		want: http.StatusServiceUnavailable,
	}} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
		if response.Code != tc.want || strings.Contains(response.Body.String(), "private") {
			t.Fatalf("%s: status %d body %q", tc.path, response.Code, response.Body.String())
		}
	}
	if calls != 1 {
		t.Fatal("liveness must not contact dependencies")
	}
}
