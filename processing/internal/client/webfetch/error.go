package webfetch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/horizoonn/relay/processing/internal/domain"
)

type FetchError = domain.FetchError

func classifyError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	if failure, ok := errors.AsType[*FetchError](err); ok {
		return failure
	}
	var timeout net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		(errors.As(err, &timeout) && timeout.Timeout()) {
		return &FetchError{
			Code:      domain.ErrorFetchTimeout,
			Retryable: true,
		}
	}
	if dns, ok := errors.AsType[*net.DNSError](err); ok {
		return &FetchError{
			Code:      domain.ErrorFetchUnavailable,
			Retryable: !dns.IsNotFound,
		}
	}
	var connection *net.OpError
	retryable := errors.As(err, &connection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	return &FetchError{
		Code:      domain.ErrorFetchUnavailable,
		Retryable: retryable,
	}
}

func statusError(status int, retryAfter string, now time.Time) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &FetchError{Code: domain.ErrorHTTPAccessDenied}
	case http.StatusNotFound, http.StatusGone:
		return &FetchError{Code: domain.ErrorHTTPNotFound}
	case http.StatusTooManyRequests:
		return &FetchError{
			Code:       domain.ErrorHTTPRateLimited,
			Retryable:  true,
			RetryAfter: parseRetryAfter(retryAfter, now),
		}
	case http.StatusRequestTimeout:
		return &FetchError{
			Code:      domain.ErrorFetchTimeout,
			Retryable: true,
		}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &FetchError{
			Code:       domain.ErrorFetchUnavailable,
			Retryable:  true,
			RetryAfter: parseRetryAfter(retryAfter, now),
		}
	default:
		return &FetchError{Code: domain.ErrorFetchUnavailable}
	}
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds >= uint64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(value)
	if err != nil || !when.After(now) {
		return 0
	}
	return min(when.Sub(now), maxRetryAfter)
}
