package identityv1

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"

	"github.com/ogen-go/ogen/middleware"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/shared/pkg/openapi/identity/v1"
)

var (
	_ identityapi.Handler         = (*Handler)(nil)
	_ identityapi.SecurityHandler = (*Handler)(nil)
)

type Handler struct {
	requests AccountRequests
	account  AccountService
	limiter  RateLimiter
	auth     AuthService
	sessions SessionService
	verifier *accessjwt.Verifier
	cursors  *CursorCodec
	log      *zap.Logger
}

func NewHandler(
	service AuthService,
	sessions SessionService,
	verifier *accessjwt.Verifier,
	cursors *CursorCodec,
	log *zap.Logger,
	limiter RateLimiter,
	requests AccountRequests,
	account AccountService,
) (*Handler, error) {
	handler := &Handler{
		auth:     service,
		requests: requests,
		account:  account,
		limiter:  limiter,
		sessions: sessions,
		verifier: verifier,
		cursors:  cursors,
		log:      log,
	}
	if err := handler.validate(); err != nil {
		return nil, err
	}
	return handler, nil
}

func (h *Handler) validate() error {
	if h == nil || h.auth == nil || h.sessions == nil || h.verifier == nil ||
		h.cursors == nil || h.cursors.codec == nil || h.log == nil ||
		h.limiter == nil || h.requests == nil || h.account == nil {
		return errors.New(
			"identity HTTP handler requires auth, session service, verifier, cursor codec, " +
				"logger, rate limiter and account services",
		)
	}
	return nil
}

func NewServer(
	handler *Handler,
	allowedOrigin string,
	trustedProxies []netip.Prefix,
) (http.Handler, error) {
	if err := handler.validate(); err != nil {
		return nil, err
	}
	if err := configval.HTTPSOrigin(allowedOrigin); err != nil {
		return nil, errors.New("invalid allowed identity HTTPS origin")
	}
	server, err := identityapi.NewServer(
		handler,
		handler,
		identityapi.WithMiddleware(func(req middleware.Request, next middleware.Next) (middleware.Response, error) {
			httpmiddleware.SetOperation(req.Context, req.OperationName)
			return next(req)
		}),
		identityapi.WithErrorHandler(handler.decodeError),
		identityapi.WithNotFound(handler.notFound),
		identityapi.WithMethodNotAllowed(handler.methodNotAllowed),
	)
	if err != nil {
		return nil, fmt.Errorf("create Identity API server: %w", err)
	}
	protected := handler.browserRequests(server, handler.limitRequests(server, server, trustedProxies), allowedOrigin)
	recovered := httpmiddleware.Recovery(handler.log, protected, func(w http.ResponseWriter, r *http.Request) {
		handler.writeProblem(w, problemFor(
			r.Context(),
			http.StatusInternalServerError,
			identityapi.ProblemCodeINTERNALERROR,
			"Internal server error",
			"An unexpected error occurred",
		))
	})
	return requestMiddleware(recovered), nil
}
