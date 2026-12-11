package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHealthProbeNeedsNoServiceConfiguration(t *testing.T) {
	t.Setenv("PROCESSING_KAFKA_BROKERS", "")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Error("probe used the wrong endpoint")
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	t.Setenv("PROCESSING_HTTP_ADDR", strings.TrimPrefix(server.URL, "http://"))
	for _, tc := range []struct{ status, code int }{{
		status: http.StatusOK,
		code:   0,
	}, {
		status: http.StatusServiceUnavailable,
		code:   1,
	}, {
		status: http.StatusFound,
		code:   1,
	}} {
		status.Store(int32(tc.status))
		var output, diagnostic bytes.Buffer
		if code := run([]string{"health"}, strings.NewReader(""), &output, &diagnostic); code != tc.code {
			t.Fatalf("status %d: exit %d", tc.status, code)
		}
		if output.Len()+diagnostic.Len() != 0 {
			t.Fatal("health probe must not print configuration or response details")
		}
	}
}
