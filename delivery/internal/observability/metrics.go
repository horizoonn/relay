package observability

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
)

type Metrics struct {
	Registry    *prometheus.Registry
	ObserveHTTP func(httpmiddleware.RequestObservation)
	read        func(context.Context) (int64, time.Time, error)
	up          *prometheus.Desc
	pending     *prometheus.Desc
	oldest      *prometheus.Desc
	ack         prometheus.Histogram
	streams     prometheus.Gauge
}

func New(read func(context.Context) (int64, time.Time, error)) *Metrics {
	registry := prometheus.NewRegistry()
	m := &Metrics{
		Registry:    registry,
		ObserveHTTP: httpmetrics.Register(registry),
		read:        read,
		up:          prometheus.NewDesc("relay_delivery_snapshot_up", "Whether the delivery backlog snapshot succeeded.", nil, nil),
		pending:     prometheus.NewDesc("relay_delivery_pending", "Deliveries awaiting a client acknowledgement.", nil, nil),
		oldest:      prometheus.NewDesc("relay_delivery_oldest_pending_age_seconds", "Age of the oldest pending delivery.", nil, nil),
		ack: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "relay_delivery_ack_latency_seconds",
			Help:    "Time from delivery creation to the first committed client acknowledgement.",
			Buckets: []float64{.1, .5, 1, 2, 5, 15, 60, 300, 1800, 3600, 86400},
		}),
		streams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "relay_delivery_sse_connections",
			Help: "Established SSE connections currently open.",
		}),
	}
	registry.MustRegister(m, m.ack, m.streams)
	return m
}

func (m *Metrics) ObserveAcknowledgement(elapsed time.Duration) {
	m.ack.Observe(max(0, elapsed.Seconds()))
}

func (m *Metrics) OpenStream() func() {
	m.streams.Inc()
	return m.streams.Dec
}

func (m *Metrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- m.up
	ch <- m.pending
	ch <- m.oldest
}

func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	count, oldest, err := m.read(ctx)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 0)
		return
	}
	age := 0.0
	if !oldest.IsZero() {
		age = max(0, time.Since(oldest).Seconds())
	}
	ch <- prometheus.MustNewConstMetric(m.up, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(m.pending, prometheus.GaugeValue, float64(count))
	ch <- prometheus.MustNewConstMetric(m.oldest, prometheus.GaugeValue, age)
}
