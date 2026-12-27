package app

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/horizoonn/relay/platform/pkg/tlsconfig"

	"github.com/horizoonn/relay/content/internal/config"
	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	deliverygrpc "github.com/horizoonn/relay/content/internal/transport/grpc/deliveryv1"
	processinggrpc "github.com/horizoonn/relay/content/internal/transport/grpc/processingv1"
	"github.com/horizoonn/relay/content/internal/usecase"
	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

func newGRPCServer(
	cfg config.GRPCServerConfig,
	processingService *processing.InternalService,
	deliveryReader usecase.DeliveryReader,
	registry prometheus.Registerer,
	log *zap.Logger,
) (*grpc.Server, error) {
	settings, err := tlsconfig.LoadServer(cfg.CertFile, cfg.KeyFile, cfg.AllowInsecure)
	if err != nil {
		return nil, fmt.Errorf("load gRPC TLS config: %w", err)
	}

	var policies []grpcserver.ServicePolicy
	maxRecv, maxSend := 0, 0
	if cfg.ProcessingEnabled {
		policies = append(policies, processinggrpc.Policy(cfg.ProcessingToken))
		maxRecv = max(maxRecv, processinggrpc.MaxRecvMsgBytes)
		maxSend = max(maxSend, processinggrpc.MaxSendMsgBytes)
	}
	if cfg.DeliveryEnabled {
		policies = append(policies, deliverygrpc.Policy(cfg.DeliveryToken))
		maxRecv = max(maxRecv, deliverygrpc.MaxRecvMsgBytes)
		maxSend = max(maxSend, deliverygrpc.MaxSendMsgBytes)
	}

	server, err := grpcserver.NewServer(grpcserver.Options{
		Services:        policies,
		Metrics:         registry,
		TLS:             settings,
		AllowInsecure:   cfg.AllowInsecure,
		RequestTimeout:  cfg.RequestTimeout,
		MaxRecvMsgBytes: maxRecv,
		MaxSendMsgBytes: maxSend,
	}, log)
	if err != nil {
		return nil, fmt.Errorf("initialize gRPC server: %w", err)
	}

	if cfg.ProcessingEnabled {
		if err = processinggrpc.Register(server, processinggrpc.NewHandler(processingService)); err != nil {
			return nil, fmt.Errorf("register processing gRPC: %w", err)
		}
	}
	if cfg.DeliveryEnabled {
		if err = deliverygrpc.Register(server, deliveryReader); err != nil {
			return nil, fmt.Errorf("register delivery gRPC: %w", err)
		}
	}
	return server, nil
}
