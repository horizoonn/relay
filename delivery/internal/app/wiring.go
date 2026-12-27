package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/httpprobe"
	"github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/platform/pkg/tlsconfig"

	"github.com/horizoonn/relay/delivery/internal/client/contentgrpc"
	"github.com/horizoonn/relay/delivery/internal/config"
	"github.com/horizoonn/relay/delivery/internal/observability"
	deliverypg "github.com/horizoonn/relay/delivery/internal/repository/postgres"
	deliveryhttp "github.com/horizoonn/relay/delivery/internal/transport/http/deliveryv1"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

const defaultQueryTimeout = 5 * time.Second

const (
	httpMaxHeaderBytes    = 16 << 10
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 10 * time.Second
	httpWriteTimeout      = 10 * time.Second
	httpIdleTimeout       = time.Minute
)

func New(ctx context.Context, cfg config.Config, log *zap.Logger) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate Delivery config: %w", err)
	}
	if log == nil {
		return nil, errors.New("logger is required")
	}

	verifier, err := accessjwt.LoadVerifier(cfg.PublicKeys)
	if err != nil {
		return nil, fmt.Errorf("load Delivery access verifier: %w", err)
	}
	transport, err := contentTransport(cfg)
	if err != nil {
		return nil, err
	}
	content, err := contentgrpc.New(cfg.ContentAddress, cfg.ContentToken, transport)
	if err != nil {
		return nil, err
	}
	closeResources := true
	defer func() {
		if closeResources {
			_ = content.Close()
		}
	}()

	pool, err := postgres.NewPool(ctx, cfg.Postgres)
	if err != nil {
		return nil, fmt.Errorf("initialize Delivery PostgreSQL: %w", err)
	}
	defer func() {
		if closeResources {
			pool.Close()
		}
	}()

	tx := postgres.NewTxManager(pool)
	repo := deliverypg.NewRepository(tx.Executor, defaultQueryTimeout)
	metrics := observability.New(repo.PendingMetrics)
	service := delivery.NewService(repo, content, tx)
	service.ObserveAcknowledgement(metrics.ObserveAcknowledgement)
	lifecycle := delivery.NewLifecycle(repo, content, tx)
	shutdownCh := make(chan struct{})

	handler, err := deliveryhttp.NewServer(
		shutdownCh,
		service,
		verifier,
		cfg.Origin,
		cfg.CursorSigningKey,
		log,
		metrics.OpenStream,
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Delivery HTTP handler: %w", err)
	}

	a := &App{
		metricsAddress:   cfg.MetricsAddress,
		metricsHandler:   httpmetrics.Handler(metrics.Registry),
		log:              log,
		pool:             pool,
		content:          content,
		repo:             repo,
		lifecycle:        lifecycle,
		kafkaBrokers:     cfg.KafkaBrokers,
		shutdownCh:       shutdownCh,
		shutdownTimeout:  cfg.ShutdownTimeout,
		historyRetention: cfg.HistoryRetention,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpprobe.Healthz)
	mux.HandleFunc("GET /readyz", httpprobe.Readyz(a.checkReadiness))
	mux.Handle("/", handler)

	a.server = &http.Server{
		Addr:              cfg.Address,
		Handler:           httpmiddleware.AccessLogWithObserver(log, mux, metrics.ObserveHTTP),
		MaxHeaderBytes:    httpMaxHeaderBytes,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	closeResources = false
	return a, nil
}

func contentTransport(cfg config.Config) (credentials.TransportCredentials, error) {
	tlsCfg, enabled, err := tlsconfig.LoadClient(
		cfg.ContentCAFile,
		cfg.ContentServerName,
		cfg.ContentAllowInsecure,
	)
	if err != nil {
		return nil, fmt.Errorf("load Delivery Content TLS: %w", err)
	}
	if !enabled {
		return insecure.NewCredentials(), nil
	}
	return credentials.NewTLS(tlsCfg), nil
}
