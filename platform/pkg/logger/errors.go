package logger

import (
	"context"
	"errors"
	"net"

	"go.uber.org/zap"
)

type sqlStateError interface {
	error
	SQLState() string
}

func ErrorFields(err error) []zap.Field {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return []zap.Field{zap.String("error_kind", "cancelled")}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return []zap.Field{zap.String("error_kind", "timeout")}
	}
	if database, ok := errors.AsType[sqlStateError](err); ok {
		return []zap.Field{zap.String("error_kind", "postgresql"), zap.String("sqlstate", database.SQLState())}
	}
	if network, ok := errors.AsType[net.Error](err); ok && network.Timeout() {
		return []zap.Field{zap.String("error_kind", "timeout")}
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return []zap.Field{zap.String("error_kind", "connection_failed")}
	}
	return []zap.Field{zap.String("error_kind", "internal")}
}
