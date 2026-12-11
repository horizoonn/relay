package app

import (
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/tlsconfig"

	"github.com/horizoonn/relay/processing/internal/client/contentgrpc"
	"github.com/horizoonn/relay/processing/internal/client/parserprocess"
	"github.com/horizoonn/relay/processing/internal/client/webfetch"
	"github.com/horizoonn/relay/processing/internal/config"
	pgrepo "github.com/horizoonn/relay/processing/internal/repository/postgres"
	"github.com/horizoonn/relay/processing/internal/usecase/reconciliation"
	"github.com/horizoonn/relay/processing/internal/usecase/workflow"
	"github.com/horizoonn/relay/processing/internal/worker"
)

func (a *App) initializeWorkers(
	cfg config.WorkersConfig,
	repo *pgrepo.Repository,
	log *zap.Logger,
) error {
	client, err := newContentClient(cfg)
	if err != nil {
		return err
	}

	var fetcher *webfetch.Fetcher
	cleanup := func() {
		_ = client.Close()
		if fetcher != nil {
			fetcher.CloseIdleConnections()
		}
	}
	if cfg.Enabled {
		fetcher, err = webfetch.New(webfetch.DefaultConfig())
		if err != nil {
			cleanup()
			return err
		}
		var parser *parserprocess.Client
		parser, err = parserprocess.New()
		if err != nil {
			cleanup()
			return err
		}
		workflowStore := pgrepo.NewTxStore(repo, func(tx *pgrepo.Tx) workflow.Transaction { return tx })
		service := workflow.NewService(workflowStore, client, fetcher, parser, a.metrics, log)
		a.processing, err = worker.NewProcessingClient(a.pool, service, a.metrics, log)
		if err != nil {
			cleanup()
			return err
		}
	}
	if cfg.ReconciliationEnabled {
		reconcileStore := pgrepo.NewTxStore(repo, func(tx *pgrepo.Tx) reconciliation.Transaction { return tx })
		a.reconciler = worker.NewReconciler(reconciliation.NewService(reconcileStore, client, log), a.metrics, log)
	}
	a.closeWorkers = cleanup
	return nil
}

func newContentClient(cfg config.WorkersConfig) (*contentgrpc.Client, error) {
	tlsCfg, _, err := tlsconfig.LoadClient(cfg.ContentCAFile, cfg.ContentServerName, cfg.ContentAllowInsecure)
	if err != nil {
		return nil, err
	}
	return contentgrpc.New(contentgrpc.Config{
		Address:       cfg.ContentAddress,
		Token:         cfg.ContentToken,
		AllowInsecure: cfg.ContentAllowInsecure,
		TLS:           tlsCfg,
		Timeout:       cfg.ContentTimeout,
	})
}
