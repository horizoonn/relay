package deliveryv1

import (
	"context"
	"errors"
	"net/http"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"
)

var (
	errUnauthenticated = errors.New("authentication required")
	errForbidden       = errors.New("CSRF validation failed")
)

type accessKey struct{}

type requestKey struct{}

func (s *server) HandleAccessCookie(
	ctx context.Context,
	operation deliveryapi.OperationName,
	token deliveryapi.AccessCookie,
) (context.Context, error) {
	httpmiddleware.SetOperation(ctx, operation)
	access, err := s.verifier.Verify(token.APIKey)
	if err != nil {
		return ctx, errUnauthenticated
	}
	return context.WithValue(ctx, accessKey{}, access), nil
}

func (s *server) HandleCsrfHeader(
	ctx context.Context,
	_ deliveryapi.OperationName,
	token deliveryapi.CsrfHeader,
) (context.Context, error) {
	access, ok := accessFromContext(ctx)
	if !ok {
		return ctx, errUnauthenticated
	}
	r, ok := requestFromContext(ctx)
	if !ok || !httpmiddleware.ValidateCSRF(r, s.origin, token.APIKey, access.CSRFHash) {
		return ctx, errForbidden
	}
	return ctx, nil
}

func accessFromContext(ctx context.Context) (accessjwt.Access, bool) {
	access, ok := ctx.Value(accessKey{}).(accessjwt.Access)
	return access, ok
}

func requestFromContext(ctx context.Context) (*http.Request, bool) {
	r, ok := ctx.Value(requestKey{}).(*http.Request)
	return r, ok
}

func owner(ctx context.Context) uuid.UUID {
	access, _ := accessFromContext(ctx)
	return access.UserID
}
