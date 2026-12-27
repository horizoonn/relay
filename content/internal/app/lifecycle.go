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
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/lifecycle"
)

func (a *App) serve(ctx context.Context) (runErr error) {
	if a.grpcServer != nil {
		defer a.grpcServer.Stop()
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	defer func() { _ = listener.Close() }()

	var grpcListener net.Listener
	if a.grpcServer != nil {
		grpcListener, err = (&net.ListenConfig{}).Listen(ctx, "tcp", a.grpcAddress)
		if err != nil {
			return fmt.Errorf("listen gRPC: %w", err)
		}
		defer func() { _ = grpcListener.Close() }()
		storeAddress(&a.grpcListenAddress, grpcListener.Addr().String())
	}

	if a.metricsAddress != "" && a.metricsHandler != nil {
		stopMetrics, metricsErr := httpmetrics.Start(
			ctx,
			a.metricsAddress,
			a.metricsHandler,
			a.log,
		)
		if metricsErr != nil {
			return metricsErr
		}
		defer stopMetrics()
	}

	storeAddress(&a.listenAddress, listener.Addr().String())
	serveErr := make(chan error, 2)
	servers := 1
	go serveHTTP(a.server, listener, "HTTP", serveErr)
	if grpcListener != nil {
		servers++
		go serveGRPC(a.grpcServer, grpcListener, serveErr)
		a.log.Info("Content gRPC server started", zap.String("address", grpcListener.Addr().String()))
	}

	stopWorkers := a.startBackgroundWorkers(ctx)
	drainTimeout := a.shutdownTimeout / 2
	defer func() {
		if err := stopWorkers(drainTimeout); err != nil {
			a.log.Error("Content background workers shutdown deadline exceeded", zap.Duration("timeout", drainTimeout))
			runErr = errors.Join(runErr, err)
		}
	}()

	a.acceptingRequests.Store(true)
	a.log.Info("Content HTTP server started", zap.String("address", listener.Addr().String()))

	select {
	case runErr = <-serveErr:
		servers--
	case <-ctx.Done():
	}
	a.acceptingRequests.Store(false)
	runErr = errors.Join(runErr, a.shutdown(ctx))

	for range servers {
		runErr = errors.Join(runErr, <-serveErr)
	}
	return runErr
}

func (a *App) startBackgroundWorkers(ctx context.Context) func(time.Duration) error {
	workerCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	if a.outbox != nil {
		workers.Go(func() { a.outbox.Run(workerCtx) })
	}
	if a.cleaner != nil {
		workers.Go(func() { a.cleaner.Run(workerCtx) })
	}
	if a.receipts != nil {
		workers.Go(func() { a.receipts.Run(workerCtx) })
	}
	return func(timeout time.Duration) error {
		cancel()
		return lifecycle.WaitWorkers(&workers, timeout)
	}
}

func serveHTTP(server *http.Server, listener net.Listener, name string, results chan<- error) {
	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("serve %s: %w", name, err)
	}
	results <- err
}

func serveGRPC(server *grpc.Server, listener net.Listener, results chan<- error) {
	err := server.Serve(listener)
	if errors.Is(err, grpc.ErrServerStopped) {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("serve gRPC: %w", err)
	}
	results <- err
}

func (a *App) shutdown(ctx context.Context) error {
	var shutdownErr error

	shutdownTimeout := a.shutdownTimeout / 2
	if a.grpcServer != nil {
		shutdownTimeout = min(shutdownTimeout, 15*time.Second)
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	grpcDone := make(chan struct{})
	if a.grpcServer != nil {
		go func() {
			a.grpcServer.GracefulStop()
			close(grpcDone)
		}()
	}
	if err := shutdownHTTP(shutdownCtx, a.server, "HTTP"); err != nil {
		shutdownErr = errors.Join(shutdownErr, err)
	}
	if a.grpcServer != nil {
		shutdownErr = errors.Join(shutdownErr, awaitGRPCStop(shutdownCtx, a.grpcServer, grpcDone))
	}
	return shutdownErr
}

func shutdownHTTP(ctx context.Context, server *http.Server, name string) error {
	err := server.Shutdown(ctx)
	if err == nil {
		return nil
	}
	shutdownErr := fmt.Errorf("shutdown %s: %w", name, err)
	if closeErr := server.Close(); closeErr != nil {
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("close %s: %w", name, closeErr))
	}
	return shutdownErr
}

func awaitGRPCStop(
	ctx context.Context,
	server *grpc.Server,
	done <-chan struct{},
) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		server.Stop()
		<-done
		return fmt.Errorf("shutdown gRPC: %w", ctx.Err())
	}
}
