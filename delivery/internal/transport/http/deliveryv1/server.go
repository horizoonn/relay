package deliveryv1

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ogen-go/ogen/middleware"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/security/accessjwt"
	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

var (
	_ deliveryapi.Handler         = (*server)(nil)
	_ deliveryapi.SecurityHandler = (*server)(nil)
)

type server struct {
	openStream func() func()
	service    *delivery.Service
	verifier   *accessjwt.Verifier
	cursors    cursorCodec
	origin     string
	log        *zap.Logger
	shutdown   <-chan struct{}
	streams    streamHub
}

func NewServer(
	shutdown <-chan struct{},
	service *delivery.Service,
	verifier *accessjwt.Verifier,
	origin, cursorKey string,
	log *zap.Logger,
	openStream func() func(),
) (http.Handler, error) {
	if service == nil || verifier == nil || log == nil || origin == "" {
		return nil, errors.New("delivery HTTP server requires service, verifier, logger, and origin")
	}
	cursors, err := newCursorCodec(cursorKey)
	if err != nil {
		return nil, err
	}
	handler := &server{
		openStream: openStream,
		service:    service,
		verifier:   verifier,
		cursors:    cursors,
		origin:     origin,
		log:        log,
		shutdown:   shutdown,
	}
	router, err := deliveryapi.NewServer(
		handler, handler, handler,
		deliveryapi.WithMiddleware(recordOperation),
		deliveryapi.WithErrorHandler(handler.protocolError),
		deliveryapi.WithNotFound(handler.notFound),
		deliveryapi.WithMethodNotAllowed(handler.methodNotAllowed),
	)
	if err != nil {
		return nil, err
	}

	regular := httpmiddleware.Deadline(router, 5*time.Second)
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.CookiesNamed("__Host-relay_access")) > 1 || len(r.CookiesNamed("__Host-relay_csrf")) > 1 {
			handler.protocolError(r.Context(), w, r, domain.ErrInvalid)
			return
		}
		if len(r.Header.Values("Idempotency-Key")) > 1 {
			handler.protocolError(r.Context(), w, r, domain.ErrInvalid)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		r = r.WithContext(context.WithValue(r.Context(), requestKey{}, r))
		if route, ok := router.FindPath(r.Method, r.URL); ok && route.Name() == deliveryapi.StreamEventsOperation {
			router.ServeHTTP(w, r)
			return
		}
		regular.ServeHTTP(w, r)
	})
	safe := httpmiddleware.Recovery(log, dispatch, func(w http.ResponseWriter, r *http.Request) {
		handler.protocolError(r.Context(), w, r, nil)
	})
	return httpmiddleware.RequestIDs(httpmiddleware.PrivateResponses(safe)), nil
}

func recordOperation(req middleware.Request, next middleware.Next) (middleware.Response, error) {
	httpmiddleware.SetOperation(req.Context, req.OperationName)
	return next(req)
}
