package app

import (
	"fmt"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/tlsconfig"

	"github.com/horizoonn/relay/content/internal/config"
	deliverygrpc "github.com/horizoonn/relay/content/internal/transport/grpc/deliveryv1"
	"github.com/horizoonn/relay/content/internal/usecase"
)

func newDeliveryServer(
	cfg config.GRPCServerConfig,
	reader usecase.DeliveryReader,
	log *zap.Logger,
) (*grpc.Server, error) {
	settings, _, err := tlsconfig.LoadServer(cfg.CertFile, cfg.KeyFile, cfg.AllowInsecure)
	if err != nil {
		return nil, fmt.Errorf("load Delivery gRPC TLS config: %w", err)
	}
	return deliverygrpc.NewServer(reader, deliverygrpc.ServerOptions{
		Token:          cfg.Token,
		TLS:            settings,
		AllowInsecure:  cfg.AllowInsecure,
		RequestTimeout: cfg.RequestTimeout,
	}, log)
}
