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

func TestShutdownDeadlineBoundsResourceClose(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "host=127.0.0.1 port=1 user=test dbname=test sslmode=disable pool_min_conns=0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	application := &App{
		log:             zap.NewNop(),
		pool:            pool,
		shutdownTimeout: 50 * time.Millisecond,
		server: &http.Server{
			Addr:              "127.0.0.1:0",
			ReadHeaderTimeout: time.Second,
		},
		sessions: func(context.Context, time.Time, int) (int64, error) {
			close(entered)
			<-release
			return 0, nil
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("background cleaner did not start")
	}
	cancel()
	select {
	case runErr := <-done:
		if !errors.Is(runErr, context.DeadlineExceeded) {
			t.Fatalf("expected deadline error, got %v", runErr)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown blocked past deadline")
	}
}
