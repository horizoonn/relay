package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

func Run(ctx context.Context, timeout time.Duration, serve func(context.Context) error, closeResources func() error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := serve(ctx)
		cancel()
		done <- errors.Join(err, closeResources())
	}()
	<-ctx.Done()
	if timeout <= 0 {
		return <-done
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("service shutdown after %s: %w", timeout, context.DeadlineExceeded)
	}
}

func WaitWorkers(workers *sync.WaitGroup, timeout time.Duration) error {
	if timeout <= 0 {
		workers.Wait()
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		workers.Wait()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return fmt.Errorf("stop background workers: %w", context.DeadlineExceeded)
	}
}
