package processingv1

import (
	"errors"

	"google.golang.org/grpc"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
)

const (
	ServicePrefix   = "/relay.content.processing.v1."
	MaxRecvMsgBytes = 6 << 20
	MaxSendMsgBytes = 4 << 20
)

func Policy(token string) grpcserver.ServicePolicy {
	return grpcserver.ServicePolicy{
		Prefix:       ServicePrefix,
		Name:         "processing",
		Token:        token,
		PanicMessage: "Processing request failed",
	}
}

func Register(server grpc.ServiceRegistrar, handler *Handler) error {
	if server == nil || handler == nil || handler.service == nil {
		return errors.New("processing gRPC requires server and handler")
	}
	pb.RegisterContentProcessingServiceServer(server, handler)
	return nil
}
