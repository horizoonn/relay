package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/httpprobe"
	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

	"github.com/horizoonn/relay/content/internal/client/kafka"
	"github.com/horizoonn/relay/content/internal/config"
	"github.com/horizoonn/relay/content/internal/observability"
	contentpg "github.com/horizoonn/relay/content/internal/repository/postgres"
	contenthttp "github.com/horizoonn/relay/content/internal/transport/http/contentv1"
	"github.com/horizoonn/relay/content/internal/usecase/capture"
	"github.com/horizoonn/relay/content/internal/usecase/collection"
	"github.com/horizoonn/relay/content/internal/usecase/item"
	"github.com/horizoonn/relay/content/internal/usecase/outbox"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
	"github.com/horizoonn/relay/content/internal/usecase/republish"
	"github.com/horizoonn/relay/content/internal/usecase/retention"
	"github.com/horizoonn/relay/content/internal/usecase/search"
	"github.com/horizoonn/relay/content/internal/worker"
)

const (
	dbQueryTimeout        = 5 * time.Second
	httpRequestDeadline   = 15 * time.Second
	httpMaxHeaderBytes    = 16 << 10
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpWriteTimeout      = 30 * time.Second
	httpIdleTimeout       = 60 * time.Second
)

func New(
	ctx context.Context,
	cfg config.Config,
	log *zap.Logger,
) (application *App, initErr error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate Content config: %w", err)
	}
	if log == nil {
		return nil, errors.New("logger is required")
	}
	verifier, err := accessjwt.LoadVerifier(cfg.Access.PublicKeyFiles)
	if err != nil {
		return nil, fmt.Errorf("initialize access verifier: %w", err)
	}
	pool, err := postgres.NewPool(ctx, cfg.Postgres)
	if err != nil {
		return nil, fmt.Errorf("initialize Content PostgreSQL: %w", err)
	}
	client, limiter, err := newRedisLimiter(ctx, cfg.Redis, cfg.RateLimit, log)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("initialize Content rate limiter: %w", err)
	}
	closePool := true
	defer func() {
		if closePool {
			pool.Close()
			if closeErr := client.Close(); closeErr != nil {
				initErr = errors.Join(initErr, fmt.Errorf("close Redis after initialization failure: %w", closeErr))
			}
		}
	}()

	tx := postgres.NewTxManager(pool)
	repo := contentpg.NewRepository(tx.Executor, dbQueryTimeout)

	metrics := observability.New(repo.OutboxStats)
	captureService := capture.NewService(repo, repo, repo, tx)
	itemService := item.NewService(repo, repo, tx)
	collectionService := collection.NewService(repo)
	searchService := search.NewService(repo)
	cursors, err := contenthttp.NewCursorCodec([]byte(cfg.HTTP.CursorKey))
	if err != nil {
		return nil, fmt.Errorf("initialize cursor codec: %w", err)
	}
	handler, err := contenthttp.NewHandler(
		captureService,
		itemService,
		collectionService,
		searchService,
		processing.NewService(repo, repo, tx),
		cursors,
		log,
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Content HTTP handler: %w", err)
	}
	api, err := contenthttp.NewServer(handler, verifier, cfg.HTTP.AllowedOrigin, limiter)
	if err != nil {
		return nil, fmt.Errorf("initialize Content HTTP server: %w", err)
	}

	a := &App{
		log:             log,
		pool:            pool,
		redis:           client,
		receipts:        worker.NewReceiptCleanup(repo, log),
		shutdownTimeout: cfg.App.ShutdownTimeout,
	}
	if cfg.ProcessingRetentionEnabled {
		a.cleaner = worker.NewCleaner(metrics.Cleaner(retention.NewService(repo, tx)), log)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpprobe.Healthz)
	mux.HandleFunc("GET /readyz", httpprobe.Readyz(a.checkReadiness))
	mux.Handle("/", httpmiddleware.Deadline(api, httpRequestDeadline))
	a.server = &http.Server{
		Addr:              cfg.HTTP.Address,
		Handler:           httpmiddleware.AccessLogWithObserver(log, mux, metrics.ObserveHTTP),
		MaxHeaderBytes:    httpMaxHeaderBytes,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	if cfg.HTTP.MetricsAddress != "" {
		a.metricsAddress = cfg.HTTP.MetricsAddress
		a.metricsHandler = metrics.Handler()
	}
	if cfg.ProcessingGRPC.Enabled {
		a.processingServer, err = newProcessingServer(
			cfg.ProcessingGRPC,
			processing.NewInternalService(repo, repo, tx),
			log,
		)
		if err != nil {
			return nil, err
		}
		a.processingAddress = cfg.ProcessingGRPC.Address
	}
	if cfg.DeliveryGRPC.Enabled {
		a.deliveryServer, err = newDeliveryServer(cfg.DeliveryGRPC, repo, log)
		if err != nil {
			return nil, err
		}
		a.deliveryAddress = cfg.DeliveryGRPC.Address
	}
	if cfg.Outbox.Enabled {
		publisher, err := kafka.NewPublisher(cfg.Outbox.Brokers)
		if err != nil {
			return nil, fmt.Errorf("initialize Outbox publisher: %w", err)
		}
		var republisher *republish.Service
		if cfg.Outbox.RepublishEnabled {
			republisher = republish.NewService(repo, tx)
		}
		a.outbox = worker.NewOutbox(
			contentpg.NewOutboxLeader(pool),
			outbox.NewService(repo, metrics.Publisher(publisher)),
			republisher,
			log,
		)
		a.closePublisher = publisher.Close
	}
	closePool = false
	return a, nil
}
