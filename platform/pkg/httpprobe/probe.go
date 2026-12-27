package httpprobe

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"os"
	"time"
)

const (
	defaultReadinessTimeout = time.Second
	defaultProbeTimeout     = 2 * time.Second
)

func Healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func Readyz(check func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), defaultReadinessTimeout)
		defer cancel()
		if check == nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		if err := check(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

func ProbeReady(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultProbeTimeout)
	defer cancel()

	target := "http://" + net.JoinHostPort(host, port) + "/readyz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) //nolint:gosec // Health probe targets operator-configured listen address.
	if err != nil {
		return false
	}

	client := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()

	response, err := client.Do(req) //nolint:gosec // Health probe targets operator-configured listen address.
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func RunEnvCheck(envVar, defaultAddr string) int {
	if ProbeReady(cmp.Or(os.Getenv(envVar), defaultAddr)) {
		return 0
	}
	return 1
}
