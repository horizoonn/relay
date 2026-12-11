package grpcserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/logger"
)

const (
	maxHeaderListBytes = 16 << 10
	connectionTimeout  = 5 * time.Second
	maxRequestTimeout  = 15 * time.Second
)

type Options struct {
	Name            string
	Token           string
	TLS             *tls.Config
	AllowInsecure   bool
	RequestTimeout  time.Duration
	MaxRecvMsgBytes int
	MaxSendMsgBytes int
	LogUnavailable  bool
	PanicMessage    string
}

func NewServer(opts Options, log *zap.Logger) (*grpc.Server, error) {
	if log == nil || configval.ServiceToken(opts.Token) != nil {
		return nil, fmt.Errorf("%s gRPC requires logger and valid token", opts.Name)
	}
	if (opts.TLS == nil) != opts.AllowInsecure {
		return nil, fmt.Errorf("%s gRPC requires TLS or explicit development plaintext", opts.Name)
	}
	if opts.RequestTimeout <= 0 || opts.RequestTimeout > maxRequestTimeout {
		return nil, fmt.Errorf("%s gRPC requires bounded request timeout", opts.Name)
	}
	if opts.MaxRecvMsgBytes <= 0 || opts.MaxSendMsgBytes <= 0 {
		return nil, errors.New("gRPC message size limits must be positive")
	}

	serverOpts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(opts.MaxRecvMsgBytes),
		grpc.MaxSendMsgSize(opts.MaxSendMsgBytes),
		grpc.MaxHeaderListSize(maxHeaderListBytes),
		grpc.ConnectionTimeout(connectionTimeout),
		grpc.UnaryInterceptor(serviceInterceptor(opts, log)),
	}
	if opts.TLS != nil {
		tlsConfig := opts.TLS.Clone()
		tlsConfig.MinVersion = tls.VersionTLS13
		serverOpts = append(serverOpts, grpc.Creds(credentials.NewTLS(tlsConfig)))
	}
	return grpc.NewServer(serverOpts...), nil
}

func serviceInterceptor(opts Options, log *zap.Logger) grpc.UnaryServerInterceptor {
	expected := sha256.Sum256([]byte("Bearer " + opts.Token))
	panicMessage := opts.PanicMessage
	if panicMessage == "" {
		panicMessage = opts.Name + " RPC failed"
	}
	logMessage := opts.Name + " RPC failed"
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		next grpc.UnaryHandler,
	) (response any, callErr error) {
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
			return nil, status.Error(codes.Unauthenticated, "service authentication required")
		}
		presented := sha256.Sum256([]byte(values[0]))
		if subtle.ConstantTimeCompare(expected[:], presented[:]) != 1 {
			return nil, status.Error(codes.Unauthenticated, "service authentication required")
		}
		ctx, cancel := context.WithTimeout(ctx, opts.RequestTimeout)
		defer cancel()
		defer func() {
			if recover() != nil {
				response = nil
				callErr = status.Error(codes.Internal, panicMessage)
			}
			code := status.Code(callErr)
			if code == codes.Internal || (opts.LogUnavailable && code == codes.Unavailable) {
				fields := append(
					[]zap.Field{
						zap.String("method", info.FullMethod),
						zap.String("code", code.String()),
					},
					logger.ErrorFields(callErr)...,
				)
				log.Error(logMessage, fields...)
			}
		}()
		return next(ctx, req)
	}
}
