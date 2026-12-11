package contentv1

import (
	"errors"
	"fmt"
	"net/http"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/configval"
	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	captureusecase "github.com/horizoonn/relay/content/internal/usecase/capture"
	collectionusecase "github.com/horizoonn/relay/content/internal/usecase/collection"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	processingusecase "github.com/horizoonn/relay/content/internal/usecase/processing"
	searchusecase "github.com/horizoonn/relay/content/internal/usecase/search"
)

var _ contentapi.Handler = (*Handler)(nil)

type Handler struct {
	processing *processingusecase.Service
	capture    *captureusecase.Service
	item       *itemusecase.Service
	collection *collectionusecase.Service
	search     *searchusecase.Service
	cursors    *CursorCodec
	log        *zap.Logger
}

func NewHandler(
	capture *captureusecase.Service,
	item *itemusecase.Service,
	collection *collectionusecase.Service,
	search *searchusecase.Service,
	processing *processingusecase.Service,
	cursors *CursorCodec,
	log *zap.Logger,
) (*Handler, error) {
	handler := &Handler{
		capture:    capture,
		processing: processing,
		item:       item,
		collection: collection,
		search:     search,
		cursors:    cursors,
		log:        log,
	}
	if err := handler.validate(); err != nil {
		return nil, err
	}
	return handler, nil
}

func (h *Handler) validate() error {
	if h == nil || h.capture == nil || h.item == nil ||
		h.processing == nil || h.collection == nil || h.search == nil || h.cursors == nil || h.log == nil {
		return errors.New("content HTTP handler requires all use cases, cursor codec and logger")
	}
	return nil
}

func NewServer(
	handler *Handler,
	verifier AccessVerifier,
	allowedOrigin string,
	limiter RateLimiter,
) (http.Handler, error) {
	if err := handler.validate(); err != nil {
		return nil, err
	}
	if verifier == nil || limiter == nil {
		return nil, errors.New("content access verifier and rate limiter are required")
	}
	if err := configval.HTTPSOrigin(allowedOrigin); err != nil {
		return nil, fmt.Errorf("invalid allowed content origin: %w", err)
	}
	server, err := contentapi.NewServer(handler, NewSecurity(verifier, allowedOrigin),
		contentapi.WithMiddleware(rateLimitMiddleware(limiter), processingBodyMiddleware),
		contentapi.WithErrorHandler(handler.decodeError),
		contentapi.WithNotFound(handler.notFound),
		contentapi.WithMethodNotAllowed(handler.methodNotAllowed),
	)
	if err != nil {
		return nil, fmt.Errorf("create Content API server: %w", err)
	}
	protected := handler.browserSecurity(bodyLimitMiddleware(server))
	recovered := httpmiddleware.Recovery(handler.log, protected, func(w http.ResponseWriter, r *http.Request) {
		handler.writeProblem(w, problemFor(r.Context(), http.StatusInternalServerError,
			contentapi.ProblemCodeINTERNALERROR, "Internal server error", "An unexpected error occurred"))
	})
	return requestIDMiddleware(recovered), nil
}
