package deliveryv1

import (
	"crypto/tls"
	"errors"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	defaultRequestTimeout = time.Second
	maxRecvMsgBytes       = 16 << 10
	maxSendMsgBytes       = 128 << 10
)

type ServerOptions struct {
	Token          string
	TLS            *tls.Config
	AllowInsecure  bool
	RequestTimeout time.Duration
}

func NewServer(
	reader usecase.DeliveryReader,
	options ServerOptions,
	log *zap.Logger,
) (*grpc.Server, error) {
	if reader == nil {
		return nil, errors.New("delivery gRPC requires reader")
	}
	timeout := options.RequestTimeout
	if timeout == 0 {
		timeout = defaultRequestTimeout
	}
	server, err := grpcserver.NewServer(grpcserver.Options{
		Name:            "delivery",
		Token:           options.Token,
		TLS:             options.TLS,
		AllowInsecure:   options.AllowInsecure,
		RequestTimeout:  timeout,
		MaxRecvMsgBytes: maxRecvMsgBytes,
		MaxSendMsgBytes: maxSendMsgBytes,
		LogUnavailable:  true,
		PanicMessage:    "delivery RPC failed",
	}, log)
	if err != nil {
		return nil, err
	}
	pb.RegisterContentDeliveryServiceServer(server, &handler{reader: reader})
	return server, nil
}
