package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/lifecycle"

	"github.com/horizoonn/relay/content/internal/worker"
)

type App struct {
	cleaner           *worker.Cleaner
	outbox            *worker.Outbox
	receipts          *worker.ReceiptCleanup
	closePublisher    func()
	grpcServer        *grpc.Server
	grpcAddress       string
	grpcListenAddress atomic.Pointer[string]
	metricsAddress    string
	metricsHandler    http.Handler
	log               *zap.Logger
	server            *http.Server
	pool              *pgxpool.Pool
	redis             *redis.Client
	shutdownTimeout   time.Duration
	acceptingRequests atomic.Bool
	listenAddress     atomic.Pointer[string]
}

func (a *App) HTTPAddress() string {
	return loadAddress(&a.listenAddress)
}

func (a *App) GRPCAddress() string {
	return loadAddress(&a.grpcListenAddress)
}

func (a *App) Run(ctx context.Context) error {
	return lifecycle.Run(ctx, a.shutdownTimeout, a.serve, a.closeResources)
}

func (a *App) closeResources() error {
	defer a.pool.Close()
	if a.closePublisher != nil {
		defer a.closePublisher()
	}
	if err := a.redis.Close(); err != nil {
		return fmt.Errorf("close Redis: %w", err)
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

func storeAddress(target *atomic.Pointer[string], address string) {
	value := address
	target.Store(&value)
}

func loadAddress(target *atomic.Pointer[string]) string {
	if value := target.Load(); value != nil {
		return *value
	}
	return ""
}
