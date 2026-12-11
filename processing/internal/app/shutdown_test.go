package app

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

func TestShutdownDeadlineIncludesClientCleanup(t *testing.T) {
	t.Parallel()
	application := testApplication(t)
	entered, release, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	application.closeWorkers = func() { close(entered); <-release; close(released) }
	defer func() { close(release); <-released; application.pool.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()
	waitUntilReady(t, application, done)
	cancel()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("shutdown never reached client cleanup")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("shutdown lost deadline: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked client cleanup bypassed shutdown deadline")
	}
	if application.accepting.Load() {
		t.Fatal("shutdown kept readiness enabled")
	}
}

func TestShutdownWaitsForCleanup(t *testing.T) {
	t.Parallel()
	application := testApplication(t)
	cleaned := false
	application.closeWorkers = func() { cleaned = true }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()
	waitUntilReady(t, application, done)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("healthy shutdown stalled")
	}
	if !cleaned || application.accepting.Load() {
		t.Fatal("shutdown returned before cleanup or remained ready")
	}
}

func TestStartupFailureCleanupHasDeadline(t *testing.T) {
	t.Parallel()
	application := testApplication(t)
	application.server.Addr = "invalid address"
	release, released := make(chan struct{}), make(chan struct{})
	application.closeWorkers = func() { <-release; close(released) }
	defer func() { close(release); <-released; application.pool.Close() }()
	done := make(chan error, 1)
	go func() { done <- application.Run(t.Context()) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("startup cleanup lost deadline: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("startup failure cleanup bypassed shutdown deadline")
	}
}

func testApplication(t *testing.T) *App {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "host=127.0.0.1 port=1 user=test dbname=test sslmode=disable pool_min_conns=0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &App{
		log:             zap.NewNop(),
		pool:            pool,
		shutdownTimeout: 50 * time.Millisecond,
		server: &http.Server{
			Addr:              "127.0.0.1:0",
			ReadHeaderTimeout: time.Second,
		},
	}
}

func waitUntilReady(t *testing.T, application *App, done <-chan error) {
	t.Helper()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !application.accepting.Load() {
		select {
		case err := <-done:
			t.Fatalf("application stopped during startup: %v", err)
		case <-timeout.C:
			t.Fatal("application never became ready")
		case <-ticker.C:
		}
	}
}
