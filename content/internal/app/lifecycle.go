package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
)

func (a *App) serve(ctx context.Context) error {
	if a.processingServer != nil {
		defer a.processingServer.Stop()
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	defer func() { _ = listener.Close() }()

	var processingListener net.Listener
	if a.processingServer != nil {
		processingListener, err = (&net.ListenConfig{}).Listen(ctx, "tcp", a.processingAddress)
		if err != nil {
			return fmt.Errorf("listen processing gRPC: %w", err)
		}
		defer func() { _ = processingListener.Close() }()
		storeAddress(&a.processingListenAddress, processingListener.Addr().String())
	}

	var deliveryListener net.Listener
	if a.deliveryServer != nil {
		defer a.deliveryServer.Stop()
		deliveryListener, err = (&net.ListenConfig{}).Listen(ctx, "tcp", a.deliveryAddress)
		if err != nil {
			return fmt.Errorf("listen Delivery gRPC: %w", err)
		}
		defer func() { _ = deliveryListener.Close() }()
		storeAddress(&a.deliveryListenAddress, deliveryListener.Addr().String())
	}

	if a.metricsAddress != "" && a.metricsHandler != nil {
		metricsAddr, stopMetrics, metricsErr := httpmetrics.StartWithAddr(
			ctx,
			a.metricsAddress,
			a.metricsHandler,
			a.log,
		)
		if metricsErr != nil {
			return metricsErr
		}
		defer stopMetrics()
		storeAddress(&a.metricsListenAddress, metricsAddr)
		a.log.Info("Content internal metrics server started", zap.String("address", metricsAddr))
	}

	storeAddress(&a.listenAddress, listener.Addr().String())
	serveErr := make(chan error, 3)
	servers := 1
	go serveHTTP(a.server, listener, "HTTP", serveErr)
	if processingListener != nil {
		servers++
		go serveGRPC(a.processingServer, processingListener, "processing", serveErr)
		a.log.Info("Content processing gRPC started", zap.String("address", processingListener.Addr().String()))
	}
	if deliveryListener != nil {
		servers++
		go serveGRPC(a.deliveryServer, deliveryListener, "Delivery", serveErr)
		a.log.Info("Content Delivery gRPC started", zap.String("address", deliveryListener.Addr().String()))
	}

	stopWorkers := a.startBackgroundWorkers(ctx)
	defer stopWorkers()

	a.acceptingRequests.Store(true)
	a.log.Info("Content HTTP server started", zap.String("address", listener.Addr().String()))

	var runErr error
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

func (a *App) startBackgroundWorkers(ctx context.Context) func() {
	var stops []func()
	start := func(run func(context.Context)) {
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			run(workerCtx)
		}()
		stops = append(stops, func() {
			cancel()
			<-done
		})
	}
	if a.outbox != nil {
		start(a.outbox.Run)
	}
	if a.cleaner != nil {
		start(a.cleaner.Run)
	}
	if a.receipts != nil {
		start(a.receipts.Run)
	}
	return func() {
		for _, stop := range slices.Backward(stops) {
			stop()
		}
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

func serveGRPC(server *grpc.Server, listener net.Listener, name string, results chan<- error) {
	err := server.Serve(listener)
	if errors.Is(err, grpc.ErrServerStopped) {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("serve %s gRPC: %w", name, err)
	}
	results <- err
}

func (a *App) shutdown(ctx context.Context) error {
	var shutdownErr error

	shutdownTimeout := a.shutdownTimeout
	if a.processingServer != nil {
		shutdownTimeout = min(shutdownTimeout, 15*time.Second)
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	grpcDone := make(chan struct{})
	if a.processingServer != nil {
		go func() {
			a.processingServer.GracefulStop()
			close(grpcDone)
		}()
	}
	deliveryDone := make(chan struct{})
	if a.deliveryServer != nil {
		go func() {
			a.deliveryServer.GracefulStop()
			close(deliveryDone)
		}()
	}
	if err := shutdownHTTP(shutdownCtx, a.server, "HTTP"); err != nil {
		shutdownErr = errors.Join(shutdownErr, err)
	}
	if a.processingServer != nil {
		shutdownErr = errors.Join(shutdownErr, awaitGRPCStop(shutdownCtx, a.processingServer, grpcDone, "processing"))
	}
	if a.deliveryServer != nil {
		shutdownErr = errors.Join(shutdownErr, awaitGRPCStop(shutdownCtx, a.deliveryServer, deliveryDone, "Delivery"))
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
	name string,
) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		server.Stop()
		<-done
		return fmt.Errorf("shutdown %s gRPC: %w", name, ctx.Err())
	}
}
