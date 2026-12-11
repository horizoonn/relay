package httpprobe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthz(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	Healthz(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, want %d", response.Code, http.StatusOK)
	}
}

func TestReadyz(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{
			name:   "available",
			status: http.StatusOK,
		},
		{
			name:   "unavailable",
			err:    errors.New("private database detail"),
			status: http.StatusServiceUnavailable,
		},
		{
			name:   "deadline exceeded",
			err:    context.DeadlineExceeded,
			status: http.StatusServiceUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			called := false
			handler := Readyz(func(ctx context.Context) error {
				called = true
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > defaultReadinessTimeout {
					t.Fatal("readiness check has no bounded deadline")
				}
				return tc.err
			})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
			if !called || response.Code != tc.status {
				t.Fatalf("called=%v status=%d, want %d", called, response.Code, tc.status)
			}
			if strings.Contains(response.Body.String(), "private database detail") {
				t.Fatal("dependency details leaked into response")
			}
		})
	}
}

func TestProbeReady(t *testing.T) {
	t.Parallel()

	if ProbeReady("not-an-address") {
		t.Fatal("invalid address reported ready")
	}

	readyServer := httptest.NewServer(Readyz(func(context.Context) error { return nil }))
	defer readyServer.Close()
	if !ProbeReady(readyServer.Listener.Addr().String()) {
		t.Fatal("healthy server reported not ready")
	}

	unreadyServer := httptest.NewServer(Readyz(func(context.Context) error { return errors.New("down") }))
	defer unreadyServer.Close()
	if ProbeReady(unreadyServer.Listener.Addr().String()) {
		t.Fatal("unhealthy server reported ready")
	}
}
