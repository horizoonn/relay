package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/postgres"
	events "github.com/horizoonn/relay/shared/pkg/events/content/v1"

	"github.com/horizoonn/relay/processing/internal/config"
	"github.com/horizoonn/relay/processing/internal/observability"
	pgrepo "github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/repository/riverqueue"
	"github.com/horizoonn/relay/processing/internal/transport/http/health"
	"github.com/horizoonn/relay/processing/internal/transport/kafka"
	"github.com/horizoonn/relay/processing/internal/usecase/ingestion"
	"github.com/horizoonn/relay/processing/internal/worker"
)

const (
	dbOperationTimeout     = 5 * time.Second
	readinessTimeout       = time.Second
	defaultShutdownTimeout = 10 * time.Second
	httpReadHeaderTimeout  = 2 * time.Second
	httpWriteTimeout       = 2 * time.Second
	httpIdleTimeout        = 30 * time.Second
	httpMaxHeaderBytes     = 8 << 10
)

type App struct {
	shutdownTimeout time.Duration
	log             *zap.Logger
	metrics         *observability.Metrics
	server          *http.Server
	accepting       atomic.Bool
	repo            *pgrepo.Repository
	cleaner         *worker.Cleaner
	reconciler      *worker.Reconciler
	processing      *river.Client[pgx.Tx]
	closeWorkers    func()
	pool            *pgxpool.Pool
	consumers       []*worker.Ingestion
}

func New(ctx context.Context, cfg config.Config, log *zap.Logger) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		return nil, errors.New("logger is required")
	}
	pool, err := postgres.NewPool(ctx, cfg.Postgres)
	if err != nil {
		return nil, err
	}
	queue, err := riverqueue.New(pool)
	if err != nil {
		pool.Close()
		return nil, err
	}
	repo := pgrepo.NewRepository(pool, queue, dbOperationTimeout)
	a := &App{
		pool:            pool,
		repo:            repo,
		log:             log,
		shutdownTimeout: defaultShutdownTimeout,
	}
	a.metrics = observability.New(repo.MetricsSnapshot)
	a.server = &http.Server{
		Addr:              cfg.HTTPAddress,
		Handler:           health.NewHandler(a.checkReadiness, a.metrics.Handler()),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
	}
	ingestionStore := pgrepo.NewTxStore(repo, func(tx *pgrepo.Tx) ingestion.Transaction { return tx })
	service := ingestion.NewService(ingestionStore)
	handler := kafka.NewHandler(service, a.metrics, log)
	if cfg.RetentionEnabled {
		a.cleaner = worker.NewCleaner(repo, a.metrics, log)
	}
	for _, subscription := range []struct{ topic, group string }{
		{events.ProcessingTopic, kafka.ProcessingGroup},
		{events.LifecycleTopic, kafka.LifecycleGroup},
	} {
		factory := func() (worker.Consumer, error) {
			return kafka.NewConsumer(ctx, cfg.Brokers, subscription.topic, subscription.group)
		}
		a.consumers = append(a.consumers, worker.NewIngestion(subscription.group, factory, handler, a.metrics, log))
	}
	if cfg.Workers.Enabled || cfg.Workers.ReconciliationEnabled {
		if err := a.initializeWorkers(cfg.Workers, repo, log); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return a, nil
}

// Run owns the process lifecycle. If shutdown exceeds its budget it returns
// without joining stuck cleanup; the command must then exit the process.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		runErr := a.serve(ctx, cancel)
		cancel()
		if a.closeWorkers != nil {
			started := time.Now()
			a.closeWorkers()
			a.logShutdownPhase("clients", started, nil)
		}
		started := time.Now()
		a.pool.Close()
		a.logShutdownPhase("postgres", started, nil)
		stopped <- runErr
	}()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}
	a.accepting.Store(false)
	started := time.Now()
	a.log.Info("Processing shutdown started")
	timeout := time.NewTimer(a.shutdownTimeout)
	defer timeout.Stop()
	select {
	case err := <-stopped:
		a.logShutdownPhase("total", started, err)
		return err
	case <-timeout.C:
		a.accepting.Store(false)
		a.log.Error(
			"Processing shutdown deadline exceeded",
			zap.String("reason", "shutdown_deadline"),
			zap.Duration("timeout", a.shutdownTimeout),
		)
		return errors.Join(errors.New("processing shutdown deadline exceeded"), context.DeadlineExceeded)
	}
}

func (a *App) runWorkers(ctx context.Context, wg *sync.WaitGroup) {
	for _, consumer := range a.consumers {
		wg.Go(func() { consumer.Run(ctx) })
	}
	if a.cleaner != nil {
		wg.Go(func() { a.cleaner.Run(ctx) })
	}
	if a.reconciler != nil {
		wg.Go(func() { a.reconciler.Run(ctx) })
	}
}

func (a *App) checkReadiness(ctx context.Context) error {
	if !a.accepting.Load() {
		return errors.New("processing is stopping")
	}
	checkCtx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	return a.repo.CheckHandoff(checkCtx)
}
