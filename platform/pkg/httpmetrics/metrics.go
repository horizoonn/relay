package httpmetrics

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
)

func Register(registry *prometheus.Registry) func(httpmiddleware.RequestObservation) {
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "relay_http_requests_total",
		Help: "Completed HTTP requests by operation and status.",
	}, []string{"operation", "status"})
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "relay_http_request_duration_seconds",
		Help:    "HTTP request duration, excluding established streams.",
		Buckets: []float64{.005, .01, .025, .05, .1, .2, .3, .5, 1, 2, 5},
	}, []string{"operation", "status"})
	registry.MustRegister(requests, duration)
	return func(request httpmiddleware.RequestObservation) {
		operation := request.Operation
		if operation == "" {
			operation = "unknown"
		}
		status := strconv.Itoa(request.Status)
		requests.WithLabelValues(operation, status).Inc()
		if !request.Streaming {
			duration.WithLabelValues(operation, status).Observe(request.Duration.Seconds())
		}
	}
}

func Handler(registry *prometheus.Registry) http.Handler {
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{
		MaxRequestsInFlight: 1,
		Timeout:             2 * time.Second,
	})
}

func Start(ctx context.Context, address string, handler http.Handler, log *zap.Logger) (func(), error) {
	_, stop, err := StartWithAddr(ctx, address, handler, log)
	return stop, err
}

func StartWithAddr(
	ctx context.Context,
	address string,
	handler http.Handler,
	log *zap.Logger,
) (string, func(), error) {
	if address == "" {
		return "", func() {}, nil
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return "", nil, fmt.Errorf("listen metrics HTTP: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", handler)
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: time.Second,
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      3 * time.Second,
		IdleTimeout:       15 * time.Second,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve metrics HTTP", zap.Error(err))
		}
	}()
	return listener.Addr().String(), func() {
		_ = server.Close()
		<-done
	}, nil
}
