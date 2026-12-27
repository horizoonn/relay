package smtp

import (
	"context"
	"errors"
	"net"
	"net/textproto"
)

var ErrUnavailable = errors.New("SMTP delivery unavailable")

type DeliveryError struct {
	Operation string
	Kind      string
	permanent bool
}

func (e *DeliveryError) Error() string {
	return "SMTP " + e.Operation + ": " + e.Kind
}

func (e *DeliveryError) Permanent() bool {
	return e.Operation == "validate" || e.permanent
}

func (e *DeliveryError) Unwrap() error { return ErrUnavailable }

func deliveryError(operation string, err error) *DeliveryError {
	result := &DeliveryError{
		Operation: operation,
		Kind:      "protocol",
	}
	if errors.Is(err, context.Canceled) {
		result.Kind = "cancelled"
		return result
	}
	if network, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || (ok && network.Timeout()) {
		result.Kind = "timeout"
		return result
	}
	if reply, ok := errors.AsType[*textproto.Error](err); ok {
		result.Kind = "smtp_rejected"
		result.permanent = operation == "recipient" && reply.Code >= 500 && reply.Code < 600
		return result
	}
	switch operation {
	case "tls":
		result.Kind = "tls_failed"
	case "authentication":
		result.Kind = "authentication_failed"
	case "connect":
		result.Kind = "connection_failed"
	}
	return result
}
