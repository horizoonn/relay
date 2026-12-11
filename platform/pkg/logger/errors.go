package logger

import (
	"context"
	"errors"
	"net"

	"go.uber.org/zap"
)

type sqlStateError interface {
	SQLState() string
}

func ErrorFields(err error) []zap.Field {
	if err == nil {
		return nil
	}
	var database sqlStateError
	var network net.Error
	var connection *net.OpError
	switch {
	case errors.Is(err, context.Canceled):
		return []zap.Field{zap.String("error_kind", "cancelled")}
	case errors.Is(err, context.DeadlineExceeded):
		return []zap.Field{zap.String("error_kind", "timeout")}
	case errors.As(err, &database):
		return []zap.Field{zap.String("error_kind", "postgresql"), zap.String("sqlstate", database.SQLState())}
	case errors.As(err, &network) && network.Timeout():
		return []zap.Field{zap.String("error_kind", "timeout")}
	case errors.As(err, &connection):
		return []zap.Field{zap.String("error_kind", "connection_failed")}
	default:
		return []zap.Field{zap.String("error_kind", "internal")}
	}
}
