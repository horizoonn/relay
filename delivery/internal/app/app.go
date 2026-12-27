package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/lifecycle"

	"github.com/horizoonn/relay/delivery/internal/client/contentgrpc"
	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
	"github.com/horizoonn/relay/delivery/internal/transport/kafka"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

type App struct {
	metricsAddress    string
	metricsHandler    http.Handler
	log               *zap.Logger
	pool              *pgxpool.Pool
	content           *contentgrpc.Client
	repo              *deliverypg.Repository
	lifecycle         *delivery.Lifecycle
	kafkaBrokers      []string
	server            *http.Server
	shutdownCh        chan struct{}
	shutdownOnce      sync.Once
	historyRetention  time.Duration
	shutdownTimeout   time.Duration
	acceptingRequests atomic.Bool
}

func (a *App) Run(ctx context.Context) error {
	return lifecycle.Run(ctx, a.shutdownTimeout, a.serve, a.closeResources)
}

func (a *App) serve(ctx context.Context) (runErr error) {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return fmt.Errorf("listen Delivery HTTP: %w", err)
	}
	defer func() { _ = listener.Close() }()
	stopMetrics, err := httpmetrics.Start(ctx, a.metricsAddress, a.metricsHandler, a.log)
	if err != nil {
		return err
	}
	defer stopMetrics()
	bound := listener.Addr().String()

	workerCtx, stopWorkers := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() { runReceiptCleanup(workerCtx, a.repo, a.log, a.historyRetention) })
	workers.Go(func() { reconcile(workerCtx, a.lifecycle, a.log) })
	if len(a.kafkaBrokers) != 0 {
		workers.Go(func() { kafka.Run(workerCtx, a.kafkaBrokers, a.lifecycle, a.log) })
	} else {
		a.log.Warn("delivery Kafka lifecycle consumer disabled because DELIVERY_KAFKA_BROKERS is empty")
	}
	drainTimeout := a.shutdownTimeout / 2
	defer func() {
		stopWorkers()
		if err := lifecycle.WaitWorkers(&workers, drainTimeout); err != nil {
			a.log.Error("delivery background workers shutdown deadline exceeded", zap.Duration("timeout", drainTimeout))
			runErr = errors.Join(runErr, err)
		}
	}()

	a.acceptingRequests.Store(true)
	a.log.Info("delivery HTTP server started", zap.String("address", bound))

	served := make(chan error, 1)
	go func() {
		served <- a.server.Serve(listener)
	}()

	select {
	case err := <-served:
		a.acceptingRequests.Store(false)
		a.signalShutdown()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve Delivery HTTP: %w", err)
	case <-ctx.Done():
		a.acceptingRequests.Store(false)
		a.signalShutdown()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
		defer cancel()

		err := a.server.Shutdown(shutdownCtx)
		if err != nil {
			err = errors.Join(err, a.server.Close())
		}
		if serveErr := <-served; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			err = errors.Join(err, serveErr)
		}
		if err != nil {
			return fmt.Errorf("shutdown Delivery HTTP: %w", err)
		}
		return nil
	}
}

func (a *App) checkReadiness(ctx context.Context) error {
	if !a.acceptingRequests.Load() {
		return errors.New("delivery server is not accepting requests")
	}
	return a.pool.Ping(ctx)
}

func (a *App) signalShutdown() {
	a.shutdownOnce.Do(func() {
		close(a.shutdownCh)
	})
}

func (a *App) closeResources() error {
	var err error
	if a.content != nil {
		err = a.content.Close()
	}
	if a.pool != nil {
		a.pool.Close()
	}
	return err
}
