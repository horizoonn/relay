package lifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestShutdownBudgetIncludesResourceCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		start := time.Now()
		err := Run(ctx, time.Second, func(context.Context) error {
			cancel()
			time.Sleep(750 * time.Millisecond)
			return nil
		}, func() error {
			<-release
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("elapsed %v error %v", time.Since(start), err)
		}
	})
}

func TestServeAndCleanupErrors(t *testing.T) {
	t.Parallel()
	serveErr, cleanupErr := errors.New("serve"), errors.New("close")
	err := Run(t.Context(), time.Second, func(context.Context) error { return serveErr }, func() error { return cleanupErr })
	if !errors.Is(err, serveErr) || !errors.Is(err, cleanupErr) {
		t.Fatal(err)
	}
}

func TestRunNonPositiveTimeoutWaitsForCleanup(t *testing.T) {
	t.Parallel()
	cleaned := false
	err := Run(t.Context(), 0, func(context.Context) error { return nil }, func() error {
		cleaned = true
		return nil
	})
	if err != nil || !cleaned {
		t.Fatalf("cleaned=%v err=%v", cleaned, err)
	}
}

func TestWaitWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var workers sync.WaitGroup
		workers.Go(func() { time.Sleep(2 * time.Second) })
		start := time.Now()
		if err := WaitWorkers(&workers, time.Second); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting for a blocked worker: %v", err)
		}
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Fatalf("timeout after %v", elapsed)
		}
		if err := WaitWorkers(&workers, 0); err != nil || time.Since(start) != 2*time.Second {
			t.Fatalf("unbounded wait: %v after %v", err, time.Since(start))
		}
		if err := WaitWorkers(&workers, time.Second); err != nil {
			t.Fatalf("waiting for finished workers: %v", err)
		}
	})
}
