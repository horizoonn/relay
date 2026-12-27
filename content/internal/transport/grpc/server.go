package grpcserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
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

type ServicePolicy struct {
	Prefix         string
	Name           string
	Token          string
	PanicMessage   string
	LogUnavailable bool
}

type Options struct {
	Metrics         prometheus.Registerer
	Services        []ServicePolicy
	TLS             *tls.Config
	AllowInsecure   bool
	RequestTimeout  time.Duration
	MaxRecvMsgBytes int
	MaxSendMsgBytes int
}

type compiledPolicy struct {
	prefix         string
	expectedToken  [sha256.Size]byte
	panicMessage   string
	logMessage     string
	logUnavailable bool
}

func NewServer(opts Options, log *zap.Logger) (*grpc.Server, error) {
	if log == nil {
		return nil, errors.New("gRPC server requires logger")
	}
	policies, err := compilePolicies(opts.Services)
	if err != nil {
		return nil, err
	}
	if (opts.TLS == nil) != opts.AllowInsecure {
		return nil, errors.New("gRPC requires TLS or explicit development plaintext")
	}
	if opts.RequestTimeout <= 0 || opts.RequestTimeout > maxRequestTimeout {
		return nil, errors.New("gRPC requires bounded request timeout")
	}
	if opts.MaxRecvMsgBytes <= 0 || opts.MaxSendMsgBytes <= 0 {
		return nil, errors.New("gRPC message size limits must be positive")
	}

	serverOpts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(opts.MaxRecvMsgBytes),
		grpc.MaxSendMsgSize(opts.MaxSendMsgBytes),
		grpc.MaxHeaderListSize(maxHeaderListBytes),
		grpc.ConnectionTimeout(connectionTimeout),
	}
	var chain []grpc.UnaryServerInterceptor
	if opts.Metrics != nil {
		chain = append(chain, observeCalls(opts.Metrics))
	}
	chain = append(chain, serviceInterceptor(policies, opts.RequestTimeout, log))
	serverOpts = append(serverOpts, grpc.ChainUnaryInterceptor(chain...))
	if opts.TLS != nil {
		tlsConfig := opts.TLS.Clone()
		tlsConfig.MinVersion = tls.VersionTLS13
		serverOpts = append(serverOpts, grpc.Creds(credentials.NewTLS(tlsConfig)))
	}
	return grpc.NewServer(serverOpts...), nil
}

func compilePolicies(services []ServicePolicy) ([]compiledPolicy, error) {
	if len(services) == 0 {
		return nil, errors.New("gRPC server requires at least one service policy")
	}
	compiled := make([]compiledPolicy, 0, len(services))
	for _, svc := range services {
		if svc.Name == "" || !strings.HasPrefix(svc.Prefix, "/") {
			return nil, errors.New("gRPC service policy requires name and method prefix")
		}
		if configval.ServiceToken(svc.Token) != nil {
			return nil, fmt.Errorf("%s gRPC requires valid token", svc.Name)
		}
		expected := sha256.Sum256([]byte("Bearer " + svc.Token))
		for _, existing := range compiled {
			if expected == existing.expectedToken {
				return nil, errors.New("gRPC service tokens must be unique")
			}
			if strings.HasPrefix(svc.Prefix, existing.prefix) || strings.HasPrefix(existing.prefix, svc.Prefix) {
				return nil, fmt.Errorf("overlapping gRPC service prefixes %q and %q", existing.prefix, svc.Prefix)
			}
		}
		panicMessage := svc.PanicMessage
		if panicMessage == "" {
			panicMessage = svc.Name + " RPC failed"
		}
		compiled = append(compiled, compiledPolicy{
			prefix:         svc.Prefix,
			expectedToken:  expected,
			panicMessage:   panicMessage,
			logMessage:     svc.Name + " RPC failed",
			logUnavailable: svc.LogUnavailable,
		})
	}
	return compiled, nil
}

func matchPolicy(policies []compiledPolicy, fullMethod string) (compiledPolicy, bool) {
	for _, policy := range policies {
		if strings.HasPrefix(fullMethod, policy.prefix) {
			return policy, true
		}
	}
	return compiledPolicy{}, false
}

func serviceInterceptor(
	policies []compiledPolicy,
	requestTimeout time.Duration,
	log *zap.Logger,
) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		next grpc.UnaryHandler,
	) (response any, callErr error) {
		policy, ok := matchPolicy(policies, info.FullMethod)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "service authentication required")
		}
		values := metadata.ValueFromIncomingContext(ctx, "authorization")
		if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
			return nil, status.Error(codes.Unauthenticated, "service authentication required")
		}
		presented := sha256.Sum256([]byte(values[0]))
		if subtle.ConstantTimeCompare(policy.expectedToken[:], presented[:]) != 1 {
			return nil, status.Error(codes.Unauthenticated, "service authentication required")
		}
		ctx, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		defer func() {
			panicked := recover() != nil
			if panicked {
				response = nil
				callErr = status.Error(codes.Internal, policy.panicMessage)
			}
			code := status.Code(callErr)
			if code == codes.Internal || (policy.logUnavailable && code == codes.Unavailable) {
				fields := []zap.Field{
					zap.String("method", info.FullMethod),
					zap.String("code", code.String()),
				}
				if panicked {
					fields = append(fields,
						zap.String("error_kind", "panic"),
						zap.Strings("frames", sanitizedFrames(3, 8)),
					)
				}
				fields = append(fields, logger.ErrorFields(callErr)...)
				log.Error(policy.logMessage, fields...)
			}
		}()
		return next(ctx, req)
	}
}

func sanitizedFrames(skip, limit int) []string {
	pcs := make([]uintptr, limit)
	n := runtime.Callers(skip, pcs)
	if n == 0 {
		return nil
	}
	frames := runtime.CallersFrames(pcs[:n])
	out := make([]string, 0, n)
	for {
		frame, more := frames.Next()
		out = append(out, fmt.Sprintf("%s (%s:%d)", frame.Function, filepath.Base(frame.File), frame.Line))
		if !more {
			break
		}
	}
	return out
}

func observeCalls(reg prometheus.Registerer) grpc.UnaryServerInterceptor {
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "relay_grpc_server_duration_seconds",
		Help: "Completed unary RPCs including authentication failures, by registered method and status.",
	}, []string{"method", "code"})
	reg.MustRegister(duration)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := next(ctx, req)
		duration.WithLabelValues(info.FullMethod, status.Code(err).String()).Observe(time.Since(start).Seconds())
		return resp, err
	}
}
