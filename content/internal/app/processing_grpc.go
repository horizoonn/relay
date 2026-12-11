package app

import (
	"fmt"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/tlsconfig"

	"github.com/horizoonn/relay/content/internal/config"
	processinggrpc "github.com/horizoonn/relay/content/internal/transport/grpc/processingv1"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func newProcessingServer(
	cfg config.GRPCServerConfig,
	service *processing.InternalService,
	log *zap.Logger,
) (*grpc.Server, error) {
	settings, _, err := tlsconfig.LoadServer(cfg.CertFile, cfg.KeyFile, cfg.AllowInsecure)
	if err != nil {
		return nil, fmt.Errorf("load processing gRPC TLS config: %w", err)
	}
	server, err := processinggrpc.NewServer(processinggrpc.NewHandler(service), processinggrpc.ServerOptions{
		Token:          cfg.Token,
		TLS:            settings,
		AllowInsecure:  cfg.AllowInsecure,
		RequestTimeout: cfg.RequestTimeout,
	}, log)
	if err != nil {
		return nil, fmt.Errorf("initialize processing gRPC: %w", err)
	}
	return server, nil
}
