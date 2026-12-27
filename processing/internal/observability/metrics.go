package observability

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
)

type QueueStats struct {
	Count    int64
	OldestAt time.Time
}

type Stats struct {
	Pending       QueueStats
	ResultPending QueueStats
	Payloads      QueueStats
	Quarantined   QueueStats
}

var _ prometheus.Collector = (*Metrics)(nil)

type Metrics struct {
	Registry      *prometheus.Registry
	read          func(context.Context) (Stats, error)
	up            *prometheus.Desc
	runs          *prometheus.Desc
	age           *prometheus.Desc
	payloads      *prometheus.Desc
	payloadAge    *prometheus.Desc
	duration      *prometheus.HistogramVec
	inflight      *prometheus.GaugeVec
	retries       *prometheus.CounterVec
	ingestion     *prometheus.CounterVec
	repairs       *prometheus.CounterVec
	cleanup       *prometheus.CounterVec
	removed       *prometheus.CounterVec
	errors        *prometheus.CounterVec
	quarantine    *prometheus.Desc
	quarantineAge *prometheus.Desc
	rejections    prometheus.Counter
	kafkaErrors   *prometheus.CounterVec
}

func New(read func(context.Context) (Stats, error)) *Metrics {
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc("relay_processing_"+name, help, labels, nil)
	}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_processing_" + name,
			Help: help,
		}, labels)
	}
	m := &Metrics{
		Registry:      prometheus.NewRegistry(),
		read:          read,
		quarantine:    desc("quarantined_results", "Processing results paused for manual recovery."),
		quarantineAge: desc("oldest_quarantined_age_seconds", "Age since the oldest active quarantine began."),
		rejections: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "relay_processing_result_rejections_total", Help: "Explicit Content result rejections, including retries.",
		}),
		kafkaErrors: counter("kafka_errors_total", "Kafka consumer failures excluding shutdown.", "phase"),
		up:          desc("snapshot_up", "Whether the database metrics snapshot succeeded."),
		runs:        desc("runs", "Unfinished application runs by state.", "state"),
		age: desc(
			"oldest_run_age_seconds",
			"Oldest pending creation or result creation age; zero when empty.",
			"state",
		),
		payloads:   desc("retained_payloads", "Immutable results awaiting delivery."),
		payloadAge: desc("oldest_retained_payload_age_seconds", "Age of the oldest retained result; zero when empty."),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "relay_processing_operation_duration_seconds",
			Help:    "Operation calls by bounded operation and outcome, including failed and cancelled calls.",
			Buckets: []float64{.01, .05, .1, .25, .5, 1, 2, 5, 10, 15, 30},
		}, []string{"operation", "outcome"}),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "relay_processing_operations_in_flight",
			Help: "Parent operation calls in progress; parser includes slot waiting, not a count of live child processes.",
		}, []string{"operation"}),
		retries: counter(
			"worker_retries_total",
			"Worker retry decisions, excluding shutdown snoozes.",
			"phase",
			"reason",
		),
		ingestion: counter("ingestion_total", "Kafka handoff attempts by outcome.", "outcome"),
		repairs: counter(
			"reconciliation_total",
			"Authoritative reconciliation actions and failures, including partial passes.",
			"action",
		),
		cleanup: counter("cleanup_batches_total", "Technical retention batches by outcome.", "outcome"),
		removed: counter("cleanup_removed_total", "Rows removed by committed technical retention batches.", "kind"),
		errors:  counter("errors_total", "Unrecoverable processing errors by component and reason.", "component", "reason"),
	}
	m.errors.WithLabelValues("deliver", "corrupt_result")
	m.errors.WithLabelValues("workflow", "result_conflict")
	m.kafkaErrors.WithLabelValues("poll")
	m.kafkaErrors.WithLabelValues("commit")
	m.Registry.MustRegister(m, m.duration, m.inflight, m.retries, m.ingestion, m.repairs, m.cleanup, m.removed, m.errors, m.rejections, m.kafkaErrors)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return httpmetrics.Handler(m.Registry)
}

func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{
		m.up,
		m.runs,
		m.age,
		m.payloads,
		m.payloadAge, m.quarantine, m.quarantineAge,
	} {
		ch <- desc
	}
}

func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	snapshot, err := m.read(ctx)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(m.quarantine, prometheus.GaugeValue, float64(snapshot.Quarantined.Count))
	ch <- prometheus.MustNewConstMetric(m.quarantineAge, prometheus.GaugeValue, age(snapshot.Quarantined.OldestAt))
	for state, queue := range map[string]QueueStats{
		"pending":        snapshot.Pending,
		"result_pending": snapshot.ResultPending,
	} {
		ch <- prometheus.MustNewConstMetric(m.runs, prometheus.GaugeValue, float64(queue.Count), state)
		ch <- prometheus.MustNewConstMetric(m.age, prometheus.GaugeValue, age(queue.OldestAt), state)
	}
	ch <- prometheus.MustNewConstMetric(m.payloads, prometheus.GaugeValue, float64(snapshot.Payloads.Count))
	ch <- prometheus.MustNewConstMetric(m.payloadAge, prometheus.GaugeValue, age(snapshot.Payloads.OldestAt))
}

func age(oldest time.Time) float64 {
	if oldest.IsZero() {
		return 0
	}
	return max(0, time.Since(oldest).Seconds())
}

func (m *Metrics) StartOperation(operation string) func(string) {
	if m == nil {
		return func(string) {}
	}
	started := time.Now()
	m.inflight.WithLabelValues(operation).Inc()
	return func(outcome string) {
		m.inflight.WithLabelValues(operation).Dec()
		m.duration.WithLabelValues(operation, outcome).Observe(time.Since(started).Seconds())
	}
}

func (m *Metrics) ObserveRetry(phase, reason string) {
	if m == nil {
		return
	}
	m.retries.WithLabelValues(phase, reason).Inc()
}

func (m *Metrics) ObserveIngestion(outcome string) {
	if m == nil {
		return
	}
	m.ingestion.WithLabelValues(outcome).Inc()
}

func (m *Metrics) ObserveReconciliation(action string, count int) {
	if m == nil || count <= 0 {
		return
	}
	m.repairs.WithLabelValues(action).Add(float64(count))
}

func (m *Metrics) ObserveCleanup(outcome string, inbox, runs, cancellations int64) {
	if m == nil {
		return
	}
	m.cleanup.WithLabelValues(outcome).Inc()
	if outcome != "success" {
		return
	}
	m.removed.WithLabelValues("inbox").Add(float64(inbox))
	m.removed.WithLabelValues("runs").Add(float64(runs))
	m.removed.WithLabelValues("cancellations").Add(float64(cancellations))
}

func (m *Metrics) ObserveError(component, reason string) {
	if m == nil {
		return
	}
	m.errors.WithLabelValues(component, reason).Inc()
}

func (m *Metrics) ObserveRejection() {
	if m != nil {
		m.rejections.Inc()
	}
}

func (m *Metrics) ObserveKafkaError(phase string) {
	if m != nil {
		m.kafkaErrors.WithLabelValues(phase).Inc()
	}
}
