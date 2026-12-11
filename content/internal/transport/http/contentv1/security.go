package contentv1

import (
	"context"
	"net/http"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"
)

type principalKey struct{}

type browserKey struct{}

type principal struct {
	ownerID  uuid.UUID
	csrfHash [32]byte
}

type AccessVerifier interface {
	Verify(string) (accessjwt.Access, error)
}

var _ contentapi.SecurityHandler = (*Security)(nil)

type Security struct {
	verifier      AccessVerifier
	allowedOrigin string
}

func NewSecurity(
	verifier AccessVerifier,
	allowedOrigin string,
) *Security {
	return &Security{
		verifier:      verifier,
		allowedOrigin: allowedOrigin,
	}
}

func withBrowserRequest(ctx context.Context, request *http.Request) context.Context {
	return context.WithValue(ctx, browserKey{}, request)
}

func (s *Security) HandleAccessCookie(
	ctx context.Context,
	operation contentapi.OperationName,
	token contentapi.AccessCookie,
) (context.Context, error) {
	httpmiddleware.SetOperation(ctx, operation)
	access, err := s.verifier.Verify(token.APIKey)
	if err != nil {
		return ctx, errUnauthenticated
	}
	if access.UserID == uuid.Nil() || access.SessionID == uuid.Nil() {
		return ctx, errUnauthenticated
	}
	return context.WithValue(ctx, principalKey{}, principal{
		ownerID:  access.UserID,
		csrfHash: access.CSRFHash,
	}), nil
}

func (s *Security) HandleCsrfHeader(
	ctx context.Context,
	_ contentapi.OperationName,
	token contentapi.CsrfHeader,
) (context.Context, error) {
	p, ok := ctx.Value(principalKey{}).(principal)
	if !ok {
		return ctx, errUnauthenticated
	}
	request, ok := ctx.Value(browserKey{}).(*http.Request)
	if !ok || !httpmiddleware.ValidateCSRF(request, s.allowedOrigin, token.APIKey, p.csrfHash) {
		return ctx, errForbidden
	}
	return ctx, nil
}

func PrincipalFromContext(ctx context.Context) (uuid.UUID, error) {
	p, ok := ctx.Value(principalKey{}).(principal)
	if !ok || p.ownerID == uuid.Nil() {
		return uuid.Nil(), errUnauthenticated
	}
	return p.ownerID, nil
}
