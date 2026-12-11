package processingv1

import (
	"crypto/tls"
	"errors"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
)

const MaxMessageBytes = 1 << 20

type ServerOptions struct {
	Token          string
	TLS            *tls.Config
	AllowInsecure  bool
	RequestTimeout time.Duration
}

func NewServer(
	handler *Handler,
	options ServerOptions,
	log *zap.Logger,
) (*grpc.Server, error) {
	if handler == nil || handler.service == nil {
		return nil, errors.New("processing gRPC requires handler")
	}
	server, err := grpcserver.NewServer(grpcserver.Options{
		Name:            "processing",
		Token:           options.Token,
		TLS:             options.TLS,
		AllowInsecure:   options.AllowInsecure,
		RequestTimeout:  options.RequestTimeout,
		MaxRecvMsgBytes: MaxMessageBytes,
		MaxSendMsgBytes: MaxMessageBytes,
		PanicMessage:    "Processing request failed",
	}, log)
	if err != nil {
		return nil, err
	}
	pb.RegisterContentProcessingServiceServer(server, handler)
	return server, nil
}
