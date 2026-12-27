package deliveryv1

import (
	"errors"

	"google.golang.org/grpc"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/delivery/v1"

	grpcserver "github.com/horizoonn/relay/content/internal/transport/grpc"
	"github.com/horizoonn/relay/content/internal/usecase"
)

const (
	ServicePrefix   = "/relay.content.delivery.v1."
	MaxRecvMsgBytes = 64 << 10
	MaxSendMsgBytes = 512 << 10
)

func Policy(token string) grpcserver.ServicePolicy {
	return grpcserver.ServicePolicy{
		Prefix:         ServicePrefix,
		Name:           "delivery",
		Token:          token,
		PanicMessage:   "delivery RPC failed",
		LogUnavailable: true,
	}
}

func Register(server grpc.ServiceRegistrar, reader usecase.DeliveryReader) error {
	if server == nil || reader == nil {
		return errors.New("delivery gRPC requires server and reader")
	}
	pb.RegisterContentDeliveryServiceServer(server, &handler{reader: reader})
	return nil
}
