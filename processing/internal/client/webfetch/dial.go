package webfetch

import (
	"context"
	"crypto/tls"
	"net"
	"net/netip"
	"time"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type (
	lookupFunc func(context.Context, string, string) ([]netip.Addr, error)
	dialFunc   func(context.Context, string, string) (net.Conn, error)
)

func safeDial(lookup lookupFunc, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, endpoint string) (net.Conn, error) {
		ctx = operationContext(ctx)
		host, port, err := net.SplitHostPort(endpoint)
		if err != nil || (port != "80" && port != "443") {
			return nil, &FetchError{Code: domain.ErrorInvalidURL}
		}
		var addresses []netip.Addr
		if address, parseErr := netip.ParseAddr(host); parseErr == nil {
			addresses = []netip.Addr{address}
		} else {
			addresses, err = lookup(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
		}
		if len(addresses) == 0 {
			return nil, &FetchError{
				Code:      domain.ErrorFetchUnavailable,
				Retryable: true,
			}
		}
		for _, address := range addresses {
			if !publicAddress(address) {
				return nil, &FetchError{Code: domain.ErrorBlockedDestination}
			}
		}
		const maxDialAddresses = 16
		if len(addresses) > maxDialAddresses {
			addresses = addresses[:maxDialAddresses]
		}
		for i, address := range addresses {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			dialCtx := ctx
			cancel := func() {}
			if deadline, ok := ctx.Deadline(); ok {
				budget := time.Until(deadline) / time.Duration(len(addresses)-i)
				dialCtx, cancel = context.WithTimeout(ctx, budget)
			}
			connection, dialErr := dial(dialCtx, network, net.JoinHostPort(address.Unmap().String(), port))
			cancel()
			if dialErr == nil {
				return connection, nil
			}
			err = dialErr
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		return nil, err
	}
}

type operationContextKey struct{}

func operationContext(ctx context.Context) context.Context {
	if operation, ok := ctx.Value(operationContextKey{}).(context.Context); ok {
		return operation
	}
	return ctx
}

func safeDialTLS(dial dialFunc, config *tls.Config) dialFunc {
	return func(ctx context.Context, network, endpoint string) (net.Conn, error) {
		ctx = operationContext(ctx)
		connection, err := dial(ctx, network, endpoint)
		if err != nil {
			return nil, err
		}
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil {
			_ = connection.Close()
			return nil, err
		}
		settings := config.Clone()
		settings.ServerName = host
		secured := tls.Client(connection, settings)
		if err := secured.HandshakeContext(ctx); err != nil {
			_ = secured.Close()
			return nil, err
		}
		return secured, nil
	}
}
