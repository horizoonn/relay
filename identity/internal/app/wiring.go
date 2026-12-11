package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmetrics"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/httpprobe"
	platformpg "github.com/horizoonn/relay/platform/pkg/postgres"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"

	smtpclient "github.com/horizoonn/relay/identity/internal/client/smtp"
	"github.com/horizoonn/relay/identity/internal/config"
	"github.com/horizoonn/relay/identity/internal/password"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
	identitypg "github.com/horizoonn/relay/identity/internal/repository/postgres"
	identityhttp "github.com/horizoonn/relay/identity/internal/transport/http/identityv1"
	"github.com/horizoonn/relay/identity/internal/usecase/account"
	"github.com/horizoonn/relay/identity/internal/usecase/auth"
	"github.com/horizoonn/relay/identity/internal/usecase/email"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

const defaultQueryTimeout = 5 * time.Second

type wiredUseCases struct {
	auth     *auth.Service
	sessions *session.Service
	account  *account.Service
	requests *email.Requests
	delivery *email.Delivery
}

func New(
	ctx context.Context,
	cfg config.Config,
	log *zap.Logger,
) (application *App, initErr error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate Identity config: %w", err)
	}
	if log == nil {
		return nil, errors.New("logger is required")
	}

	issuer, verifier, err := newSigning(cfg.Signing)
	if err != nil {
		return nil, err
	}
	pool, err := platformpg.NewPool(ctx, cfg.Postgres)
	if err != nil {
		return nil, fmt.Errorf("initialize Identity PostgreSQL: %w", err)
	}
	client, limiter, err := newRedisLimiter(ctx, cfg.Redis, cfg.RateLimit, log)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("initialize Identity rate limiter: %w", err)
	}

	closeResources := true
	defer func() {
		if closeResources {
			pool.Close()
			if closeErr := client.Close(); closeErr != nil {
				initErr = errors.Join(initErr, fmt.Errorf("close Redis after initialization failure: %w", closeErr))
			}
		}
	}()

	tx := platformpg.NewTxManager(pool)
	repo := identitypg.NewRepository(tx.Executor, defaultQueryTimeout)

	cases, err := newUseCases(ctx, cfg, repo, tx, issuer, limiter, log)
	if err != nil {
		return nil, err
	}

	registry := prometheus.NewRegistry()
	a := &App{
		metricsAddress:  cfg.HTTP.MetricsAddress,
		metricsHandler:  httpmetrics.Handler(registry),
		log:             log,
		pool:            pool,
		redis:           client,
		sessions:        repo.DeleteExpiredSessions,
		tokens:          repo.DeleteExpiredAccountTokens,
		email:           cases.delivery,
		emailWorkers:    cfg.App.EmailWorkers,
		shutdownTimeout: cfg.App.ShutdownTimeout,
	}

	server, err := newHTTPServer(cfg.HTTP, cases, verifier, limiter, a.checkReadiness, log, httpmetrics.Register(registry))
	if err != nil {
		return nil, err
	}
	a.server = server
	closeResources = false
	return a, nil
}

func newUseCases(
	ctx context.Context,
	cfg config.Config,
	repo *identitypg.Repository,
	tx *platformpg.TxManager,
	issuer *accessjwt.Issuer,
	limiter *identitylimit.Limiter,
	log *zap.Logger,
) (wiredUseCases, error) {
	cipher, err := email.NewCipher([]byte(cfg.Mail.EncryptionKey))
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize email payload encryption: %w", err)
	}
	requests, err := email.NewRequests(repo, cipher, limiter)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize account email requests: %w", err)
	}
	passwords, err := password.NewHasher(cfg.App.MaxParallelPasswords)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize password hasher: %w", err)
	}
	authService, err := auth.NewService(ctx, repo, tx, issuer, passwords, limiter, requests)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize authentication service: %w", err)
	}
	sessionService, err := session.NewService(repo, repo, tx, issuer)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize session service: %w", err)
	}
	accountService, err := account.NewService(repo, tx, passwords, requests)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize account service: %w", err)
	}
	sender, err := smtpclient.New(cfg.Mail.SMTP(), log)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize SMTP sender: %w", err)
	}
	delivery, err := email.NewDelivery(repo, repo, repo, tx, cipher, sender, cfg.HTTP.AllowedOrigin)
	if err != nil {
		return wiredUseCases{}, fmt.Errorf("initialize email delivery: %w", err)
	}
	return wiredUseCases{
		auth:     authService,
		sessions: sessionService,
		account:  accountService,
		requests: requests,
		delivery: delivery,
	}, nil
}

const (
	httpRequestDeadline   = 15 * time.Second
	httpMaxHeaderBytes    = 16 << 10
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpWriteTimeout      = 30 * time.Second
	httpIdleTimeout       = 60 * time.Second
)

func newHTTPServer(
	cfg config.HTTPConfig,
	cases wiredUseCases,
	verifier *accessjwt.Verifier,
	limiter *identitylimit.Limiter,
	readiness func(context.Context) error,
	log *zap.Logger,
	observe func(httpmiddleware.RequestObservation),
) (*http.Server, error) {
	cursors, err := identityhttp.NewCursorCodec([]byte(cfg.CursorSigningKey))
	if err != nil {
		return nil, fmt.Errorf("initialize session cursor codec: %w", err)
	}
	handler, err := identityhttp.NewHandler(
		cases.auth,
		cases.sessions,
		verifier,
		cursors,
		log,
		limiter,
		cases.requests,
		cases.account,
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Identity HTTP handler: %w", err)
	}
	trusted := make([]netip.Prefix, 0, len(cfg.TrustedProxyPrefixes))
	for _, raw := range cfg.TrustedProxyPrefixes {
		trusted = append(trusted, netip.MustParsePrefix(raw))
	}
	api, err := identityhttp.NewServer(handler, cfg.AllowedOrigin, trusted)
	if err != nil {
		return nil, fmt.Errorf("initialize Identity HTTP server: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpprobe.Healthz)
	mux.HandleFunc("GET /readyz", httpprobe.Readyz(readiness))
	mux.Handle("/", httpmiddleware.Deadline(api, httpRequestDeadline))
	return &http.Server{
		Addr:              cfg.Address,
		Handler:           httpmiddleware.AccessLogWithObserver(log, mux, observe),
		MaxHeaderBytes:    httpMaxHeaderBytes,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}, nil
}
