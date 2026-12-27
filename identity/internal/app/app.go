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
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/lifecycle"
)

type App struct {
	metricsAddress    string
	metricsHandler    http.Handler
	log               *zap.Logger
	server            *http.Server
	pool              *pgxpool.Pool
	redis             *redis.Client
	sessions          expiredCleaner
	tokens            expiredCleaner
	email             emailDelivery
	emailWorkers      int
	shutdownTimeout   time.Duration
	acceptingRequests atomic.Bool
	listenAddress     atomic.Pointer[string]
}

func (a *App) HTTPAddress() string {
	if address := a.listenAddress.Load(); address != nil {
		return *address
	}
	return ""
}

func (a *App) Run(ctx context.Context) error {
	return lifecycle.Run(ctx, a.shutdownTimeout, a.serve, a.closeResources)
}

func (a *App) closeResources() error {
	defer a.pool.Close()
	if a.redis != nil {
		if err := a.redis.Close(); err != nil {
			return fmt.Errorf("close Redis: %w", err)
		}
	}
	return nil
}

func (a *App) serve(ctx context.Context) (runErr error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	defer func() { _ = listener.Close() }()
	stopMetrics, err := httpmetrics.Start(ctx, a.metricsAddress, a.metricsHandler, a.log)
	if err != nil {
		return err
	}
	defer stopMetrics()
	bound := listener.Addr().String()
	a.listenAddress.Store(&bound)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- a.server.Serve(listener)
	}()
	workerCtx, stopWorkers := context.WithCancel(ctx)
	var workers sync.WaitGroup
	drainTimeout := a.shutdownTimeout / 2
	defer func() {
		stopWorkers()
		if err := lifecycle.WaitWorkers(&workers, drainTimeout); err != nil {
			a.log.Error("Identity background workers shutdown deadline exceeded", zap.Duration("timeout", drainTimeout))
			runErr = errors.Join(runErr, err)
		}
	}()
	if a.sessions != nil {
		workers.Go(func() {
			a.runSessionCleanup(workerCtx)
		})
	}
	if a.email != nil {
		workers.Go(func() {
			a.runEmailDelivery(workerCtx)
		})
	}
	a.acceptingRequests.Store(true)
	a.log.Info("Identity HTTP server started", zap.String("address", listener.Addr().String()))

	select {
	case err := <-serveErr:
		a.acceptingRequests.Store(false)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve HTTP: %w", err)
	case <-ctx.Done():
		a.acceptingRequests.Store(false)
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
	defer cancel()
	if err := a.server.Shutdown(shutdownCtx); err != nil {
		if closeErr := a.server.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close HTTP: %w", closeErr))
		}
		return fmt.Errorf("shutdown HTTP: %w", err)
	}
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", err)
	}
	return nil
}

func (a *App) checkReadiness(ctx context.Context) error {
	if !a.acceptingRequests.Load() {
		return errors.New("application is not accepting requests")
	}
	if err := a.pool.Ping(ctx); err != nil {
		return fmt.Errorf("check PostgreSQL readiness: %w", err)
	}
	return nil
}
