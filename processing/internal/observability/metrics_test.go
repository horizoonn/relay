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
)

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	response := httptest.NewRecorder()
	m.Handler().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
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

func TestQueueAgesDistinguishTheirTimestamps(t *testing.T) {
	t.Parallel()
	now := time.Now()
	metrics := New(func(context.Context) (Stats, error) {
		return Stats{
			Pending: QueueStats{
				Count:    1,
				OldestAt: now.Add(-time.Minute),
			},
			ResultPending: QueueStats{
				Count:    1,
				OldestAt: now.Add(-30 * time.Second),
			},
			Payloads: QueueStats{
				Count:    1,
				OldestAt: now.Add(-45 * time.Second),
			},
		}, nil
	})
	body := scrape(t, metrics)
	for _, tc := range []struct {
		key      string
		min, max float64
	}{
		{
			key: `relay_processing_oldest_run_age_seconds{state="pending"}`,
			min: 55,
			max: 75,
		},
		{
			key: `relay_processing_oldest_run_age_seconds{state="result_pending"}`,
			min: 25,
			max: 45,
		},
		{
			key: "relay_processing_oldest_retained_payload_age_seconds",
			min: 40,
			max: 60,
		},
	} {
		if got := metricValue(t, body, tc.key); got < tc.min || got > tc.max {
			t.Fatalf("%s = %.3f, want within [%.0f,%.0f]", tc.key, got, tc.min, tc.max)
		}
	}
}

func TestEmptyQueuesHaveZeroCountsAndAges(t *testing.T) {
	t.Parallel()
	metrics := New(func(context.Context) (Stats, error) { return Stats{}, nil })
	body := scrape(t, metrics)
	for _, state := range []string{"pending", "result_pending"} {
		for _, name := range []string{"relay_processing_runs", "relay_processing_oldest_run_age_seconds"} {
			if got := metricValue(t, body, name+`{state="`+state+`"}`); got != 0 {
				t.Fatalf("%s %s = %f", name, state, got)
			}
		}
	}
}

func TestFailedSnapshotOmitsQueueGauges(t *testing.T) {
	t.Parallel()
	fail := false
	m := New(func(context.Context) (Stats, error) {
		if fail {
			return Stats{}, errors.New("private SQL error")
		}
		return Stats{Pending: QueueStats{
			Count:    2,
			OldestAt: time.Now().Add(-time.Minute),
		}}, nil
	})
	body := scrape(t, m)
	if !strings.Contains(body, `relay_processing_runs{state="pending"} 2`) ||
		!strings.Contains(body, `relay_processing_oldest_run_age_seconds{state="result_pending"} 0`) {
		t.Fatal(body)
	}
	fail = true
	body = scrape(t, m)
	if !strings.Contains(body, "relay_processing_snapshot_up 0") ||
		strings.Contains(body, "relay_processing_runs{") ||
		strings.Contains(body, "private") {
		t.Fatal(body)
	}
}

func TestDirectObservationsAndNilSafety(t *testing.T) {
	t.Parallel()
	var nilMetrics *Metrics
	nilMetrics.StartOperation("fetch")("success")
	nilMetrics.ObserveRetry("extract", "requested")
	nilMetrics.ObserveIngestion("success")
	nilMetrics.ObserveReconciliation("replaced", 1)
	nilMetrics.ObserveCleanup("success", 1, 2, 3)
	nilMetrics.ObserveError("deliver", "corrupt_result")

	m := New(func(context.Context) (Stats, error) { return Stats{}, nil })
	finish := m.StartOperation("fetch")
	finish("timeout")
	m.ObserveRetry("extract", "requested")
	m.ObserveIngestion("invalid_event")
	m.ObserveReconciliation("replaced", 2)
	m.ObserveCleanup("internal_error", 5, 5, 5)
	m.ObserveCleanup("success", 1, 2, 3)
	m.ObserveError("deliver", "corrupt_result")

	body := scrape(t, m)
	for _, expected := range []string{
		`relay_processing_operation_duration_seconds_count{operation="fetch",outcome="timeout"} 1`,
		`relay_processing_operations_in_flight{operation="fetch"} 0`,
		`relay_processing_worker_retries_total{phase="extract",reason="requested"} 1`,
		`relay_processing_ingestion_total{outcome="invalid_event"} 1`,
		`relay_processing_reconciliation_total{action="replaced"} 2`,
		`relay_processing_cleanup_batches_total{outcome="internal_error"} 1`,
		`relay_processing_cleanup_batches_total{outcome="success"} 1`,
		`relay_processing_cleanup_removed_total{kind="inbox"} 1`,
		`relay_processing_cleanup_removed_total{kind="runs"} 2`,
		`relay_processing_cleanup_removed_total{kind="cancellations"} 3`,
		`relay_processing_errors_total{component="deliver",reason="corrupt_result"} 1`,
	} {
		if !strings.Contains(body, expected) {
			t.Fatalf("missing %s in:\n%s", expected, body)
		}
	}
}

func TestQuarantineAndAttemptErrors(t *testing.T) {
	t.Parallel()
	m := New(func(context.Context) (Stats, error) {
		return Stats{Quarantined: QueueStats{Count: 2, OldestAt: time.Now().Add(-time.Minute)}}, nil
	})
	m.ObserveRejection()
	m.ObserveKafkaError("commit")
	body := scrape(t, m)
	if metricValue(t, body, "relay_processing_quarantined_results") != 2 || metricValue(t, body, "relay_processing_oldest_quarantined_age_seconds") < 55 ||
		metricValue(t, body, "relay_processing_result_rejections_total") != 1 ||
		metricValue(t, body, `relay_processing_kafka_errors_total{phase="commit"}`) != 1 ||
		metricValue(t, body, `relay_processing_errors_total{component="deliver",reason="corrupt_result"}`) != 0 ||
		metricValue(t, body, `relay_processing_errors_total{component="workflow",reason="result_conflict"}`) != 0 {
		t.Fatal(body)
	}
}
