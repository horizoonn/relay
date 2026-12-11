package observability

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"

	"github.com/horizoonn/relay/content/internal/usecase/outbox"
)

var _ prometheus.Collector = (*Metrics)(nil)

type Metrics struct {
	ObserveHTTP  func(httpmiddleware.RequestObservation)
	registry     *prometheus.Registry
	read         func(context.Context) (outbox.Stats, error)
	up           *prometheus.Desc
	pending      *prometheus.Desc
	oldest       *prometheus.Desc
	quarantine   *prometheus.Desc
	publications *prometheus.CounterVec
	cleanup      *prometheus.CounterVec
	removed      *prometheus.CounterVec
}

func New(read func(context.Context) (outbox.Stats, error)) *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		read:     read,
		up: prometheus.NewDesc(
			"relay_content_snapshot_up",
			"Whether the database metrics snapshot succeeded.",
			nil,
			nil,
		),
		pending: prometheus.NewDesc(
			"relay_content_outbox_pending",
			"Unpublished non-quarantined events.",
			nil,
			nil,
		),
		oldest: prometheus.NewDesc(
			"relay_content_outbox_oldest_pending_age_seconds",
			"Age of the oldest unpublished non-quarantined event; zero when empty.",
			nil,
			nil,
		),
		quarantine: prometheus.NewDesc(
			"relay_content_outbox_quarantined",
			"Unpublished quarantined events.",
			nil,
			nil,
		),
		publications: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_content_outbox_publish_total",
			Help: "Broker publish calls by outcome; acknowledgement is not a database publication mark.",
		}, []string{"outcome"}),
		cleanup: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_content_cleanup_batches_total",
			Help: "Processing retention batches by outcome.",
		}, []string{"outcome"}),
		removed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "relay_content_cleanup_removed_total",
			Help: "Rows removed by committed processing retention batches.",
		}, []string{"kind"}),
	}
	m.registry.MustRegister(m, m.publications, m.cleanup, m.removed)
	m.ObserveHTTP = httpmetrics.Register(m.registry)
	return m
}

func (m *Metrics) Handler() http.Handler {
	return httpmetrics.Handler(m.registry)
}

func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{m.up, m.pending, m.oldest, m.quarantine} {
		ch <- desc
	}
}

func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stats, err := m.read(ctx)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(m.pending, prometheus.GaugeValue, float64(stats.Pending))
	ch <- prometheus.MustNewConstMetric(m.quarantine, prometheus.GaugeValue, float64(stats.Quarantined))
	age := 0.0
	if !stats.OldestPendingAt.IsZero() {
		age = max(0, time.Since(stats.OldestPendingAt).Seconds())
	}
	ch <- prometheus.MustNewConstMetric(m.oldest, prometheus.GaugeValue, age)
}
