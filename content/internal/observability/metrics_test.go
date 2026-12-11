package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/retention"
)

func scrape(t *testing.T, handler http.Handler) string {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("metrics status %d", response.Code)
	}
	return response.Body.String()
}

func metricValue(t *testing.T, body, key string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, key+" ") {
			value, err := strconv.ParseFloat(strings.Fields(line)[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	}
	t.Fatalf("missing metric %s", key)
	return 0
}

func TestSnapshotFailureIsUnknownAndDoesNotExposeDatabaseError(t *testing.T) {
	fail := false
	calls := 0
	m := New(func(ctx context.Context) (outbox.Stats, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("snapshot lacks a deadline")
		}
		if fail {
			return outbox.Stats{}, errors.New("private database credential")
		}
		return outbox.Stats{
			Pending:         3,
			Quarantined:     2,
			OldestPendingAt: time.Now().Add(-time.Minute),
		}, nil
	})
	if calls != 0 {
		t.Fatal("registration queried the database")
	}
	handler := m.Handler()
	body := scrape(t, handler)
	if !strings.Contains(body, "relay_content_outbox_pending 3") || !strings.Contains(body, "relay_content_snapshot_up 1") {
		t.Fatal(body)
	}
	if age := metricValue(t, body, "relay_content_outbox_oldest_pending_age_seconds"); age < 55 || age > 75 {
		t.Fatalf("one-minute-old event reported age %.3f", age)
	}
	fail = true
	body = scrape(t, handler)
	if !strings.Contains(body, "relay_content_snapshot_up 0") ||
		strings.Contains(body, "relay_content_outbox_pending ") ||
		strings.Contains(body, "private") {
		t.Fatal(body)
	}
}

func TestOutboxAgeForEmptyQueueAndFutureTimestamp(t *testing.T) {
	for name, stats := range map[string]outbox.Stats{
		"empty": {},
		"future": {
			Pending:         1,
			OldestPendingAt: time.Now().Add(time.Minute),
		},
	} {
		t.Run(name, func(t *testing.T) {
			metrics := New(func(context.Context) (outbox.Stats, error) { return stats, nil })
			body := scrape(t, metrics.Handler())
			if got := metricValue(t, body, "relay_content_outbox_oldest_pending_age_seconds"); got != 0 {
				t.Fatalf("age = %f, want zero", got)
			}
		})
	}
}

type retentionFunc func(context.Context, time.Time) (retention.Stats, error)

func (f retentionFunc) Batch(ctx context.Context, now time.Time) (retention.Stats, error) {
	return f(ctx, now)
}

func TestRolledBackCleanupDoesNotCountDeletedRows(t *testing.T) {
	m := New(func(context.Context) (outbox.Stats, error) { return outbox.Stats{}, nil })
	failure := errors.New("private SQL error")
	service := m.Cleaner(retentionFunc(func(context.Context, time.Time) (retention.Stats, error) {
		return retention.Stats{Published: 9}, failure
	}))
	if _, err := service.Batch(t.Context(), time.Now()); !errors.Is(err, failure) {
		t.Fatal("cleanup error changed")
	}
	body := scrape(t, m.Handler())
	if !strings.Contains(
		body,
		`relay_content_cleanup_batches_total{outcome="error"} 1`,
	) ||
		strings.Contains(body, "private") ||
		strings.Contains(body, "relay_content_cleanup_removed_total{") {
		t.Fatal(body)
	}
}

func TestConcurrentScrapeIsRejected(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	m := New(func(ctx context.Context) (outbox.Stats, error) {
		close(entered)
		select {
		case <-release:
			return outbox.Stats{}, nil
		case <-ctx.Done():
			return outbox.Stats{}, ctx.Err()
		}
	})
	handler := m.Handler()
	done := make(chan struct{})
	go func() {
		defer close(done)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	}()
	<-entered
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	close(release)
	<-done
	if response.Code != http.StatusServiceUnavailable {
		t.Fatal("parallel scrape was not rejected", response.Code)
	}
}
