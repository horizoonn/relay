package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"
)

func (a *App) serve(ctx context.Context, cancel context.CancelFunc) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return fmt.Errorf("listen Processing HTTP: %w", err)
	}
	defer func() { _ = listener.Close() }()
	if a.processing != nil {
		if err := a.processing.Start(ctx); err != nil {
			return err
		}
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- a.server.Serve(listener) }()
	a.accepting.Store(true)
	var workers sync.WaitGroup
	a.runWorkers(ctx, &workers)

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("serve Processing HTTP: %w", err)
		}
	}
	a.accepting.Store(false)
	cancel()
	stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout)
	defer stop()
	started := time.Now()
	httpErr := a.server.Shutdown(stopCtx)
	a.logShutdownPhase("http", started, httpErr)
	if httpErr != nil {
		_ = a.server.Close()
		runErr = errors.Join(runErr, fmt.Errorf("shutdown Processing HTTP: %w", httpErr))
	}
	if a.processing != nil {
		started = time.Now()
		err := a.processing.StopAndCancel(context.WithoutCancel(ctx))
		a.logShutdownPhase("river", started, err)
		runErr = errors.Join(runErr, err)
	}
	started = time.Now()
	workers.Wait()
	a.logShutdownPhase("background", started, nil)
	return runErr
}

func (a *App) logShutdownPhase(phase string, started time.Time, err error) {
	outcome := "success"
	if err != nil {
		outcome = "error"
	}
	a.log.Info(
		"Processing shutdown phase",
		zap.String("phase", phase),
		zap.String("outcome", outcome),
		zap.Duration("duration", time.Since(started)),
	)
}
