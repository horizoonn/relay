package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/observability"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
)

func TestRetryObserverFollowsWorkerDecision(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		workErr    error
		delay      time.Duration
		cancelled  bool
		wantRetry  bool
		wantReason string
	}{
		{
			name:    "stale execution is discarded",
			workErr: domain.ErrStaleExecution,
		},
		{
			name:    "deleted target is discarded",
			workErr: domain.ErrRunCancelled,
		},
		{
			name:    "corrupt result is discarded",
			workErr: domain.ErrCorruptResult,
		},
		{
			name:       "stale attempt is retried",
			workErr:    domain.ErrStaleAttempt,
			wantRetry:  true,
			wantReason: "stale",
		},
		{
			name:       "snooze requested",
			delay:      time.Second,
			wantRetry:  true,
			wantReason: "requested",
		},
		{
			name:      "shutdown snooze is excluded",
			workErr:   context.Canceled,
			cancelled: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.cancelled {
				cancel()
			}
			metrics := observability.New(func(context.Context) (observability.Stats, error) {
				return observability.Stats{}, nil
			})
			decision := finishWork(ctx, workflow.Result{RetryAfter: test.delay}, test.workErr, zap.NewNop(), "extract", metrics)
			rec := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
			body := rec.Body.String()
			if test.wantRetry {
				want := `relay_processing_worker_retries_total{phase="extract",reason="` + test.wantReason + `"} 1`
				if !strings.Contains(body, want) {
					t.Fatalf("missing %s in:\n%s", want, body)
				}
			} else if strings.Contains(body, "relay_processing_worker_retries_total{") {
				t.Fatalf("unexpected retry recorded:\n%s", body)
			}
			var snooze *river.JobSnoozeError
			if got := errors.As(decision, &snooze); got != (test.wantRetry || test.cancelled) {
				t.Fatalf("unexpected worker decision: %v", decision)
			}
		})
	}
}
