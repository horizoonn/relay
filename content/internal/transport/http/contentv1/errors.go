package contentv1

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/validate"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/platform/pkg/ratelimit"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/domain"
	captureusecase "github.com/horizoonn/relay/content/internal/usecase/capture"
	collectionusecase "github.com/horizoonn/relay/content/internal/usecase/collection"
	itemusecase "github.com/horizoonn/relay/content/internal/usecase/item"
	processingusecase "github.com/horizoonn/relay/content/internal/usecase/processing"
	searchusecase "github.com/horizoonn/relay/content/internal/usecase/search"
)

var (
	errUnauthenticated = errors.New("unauthenticated")
	errForbidden       = errors.New("forbidden")
)

func (h *Handler) NewError(
	ctx context.Context,
	err error,
) *contentapi.ProblemStatusCodeWithHeaders {
	status, code, title, detail := describeError(ctx, err)
	if status >= http.StatusInternalServerError {
		h.log.Error("content HTTP request failed", append([]zap.Field{
			zap.Int("status", status),
			zap.String("request_id", httpmiddleware.RequestID(ctx)),
		}, logger.ErrorFields(err)...)...)
	}
	problem := problemFor(ctx, status, code, title, detail)
	if exceeded, ok := errors.AsType[*ratelimit.ExceededError](err); ok {
		seconds := max(1, int(math.Ceil(exceeded.RetryAfter.Seconds())))
		problem.RetryAfter = contentapi.NewOptString(strconv.Itoa(seconds))
	}
	return problem
}

func describeError(
	ctx context.Context,
	err error,
) (int, contentapi.ProblemCode, string, string) {
	var securityErr *ogenerrors.SecurityError
	var exceeded *ratelimit.ExceededError
	switch {
	case errors.As(err, &exceeded):
		return http.StatusTooManyRequests,
			contentapi.ProblemCodeTOOMANYREQUESTS,
			"Too many requests",
			"Request rate exceeded; retry later"
	case errors.Is(err, errForbidden):
		return http.StatusForbidden,
			contentapi.ProblemCodeFORBIDDEN,
			"Forbidden",
			"CSRF validation failed"
	case errors.Is(err, errUnauthenticated):
		return http.StatusUnauthorized,
			contentapi.ProblemCodeUNAUTHENTICATED,
			"Unauthenticated",
			"Authentication is required"
	case errors.As(err, &securityErr):
		if _, e := PrincipalFromContext(ctx); e == nil {
			return http.StatusForbidden,
				contentapi.ProblemCodeFORBIDDEN,
				"Forbidden",
				"CSRF validation failed"
		}
		return http.StatusUnauthorized,
			contentapi.ProblemCodeUNAUTHENTICATED,
			"Unauthenticated",
			"Authentication is required"
	case errors.Is(err, itemusecase.ErrItemNotFound):
		return http.StatusNotFound,
			contentapi.ProblemCodeITEMNOTFOUND,
			"Item not found",
			"Item not found"
	case errors.Is(err, processingusecase.ErrNotSupported):
		return http.StatusUnprocessableEntity,
			contentapi.ProblemCodePROCESSINGNOTSUPPORTED,
			"Processing not supported",
			"Text items do not support processing"
	case errors.Is(err, processingusecase.ErrNotInitialized):
		return http.StatusConflict,
			contentapi.ProblemCodePROCESSINGNOTINITIALIZED,
			"Processing not initialized",
			"This URL has no processing intent"
	case errors.Is(err, processingusecase.ErrRetryNotAllowed):
		return http.StatusConflict,
			contentapi.ProblemCodePROCESSINGRETRYNOTALLOWED,
			"Processing retry not allowed",
			"The current run is ready without limitations"
	case errors.Is(err, captureusecase.ErrIdempotencyKeyReused),
		errors.Is(err, processingusecase.ErrIdempotencyKeyReused):
		return http.StatusConflict,
			contentapi.ProblemCodeIDEMPOTENCYKEYREUSED,
			"Idempotency key reused",
			"Idempotency key was used for a different request"
	case isValidationError(err):
		return http.StatusBadRequest,
			contentapi.ProblemCodeINVALIDREQUEST,
			"Invalid request",
			"Request validation failed"
	case isTemporaryUnavailable(err):
		return http.StatusServiceUnavailable,
			contentapi.ProblemCodeSERVICEUNAVAILABLE,
			"Service unavailable",
			"A required dependency is temporarily unavailable"
	default:
		return http.StatusInternalServerError,
			contentapi.ProblemCodeINTERNALERROR,
			"Internal server error",
			"An unexpected error occurred"
	}
}

func isValidationError(err error) bool {
	return errors.Is(err, processingusecase.ErrInvalidRequest) ||
		errors.Is(err, captureusecase.ErrInvalidCommand) ||
		errors.Is(err, itemusecase.ErrInvalidRequest) ||
		errors.Is(err, collectionusecase.ErrInvalidQuery) ||
		errors.Is(err, searchusecase.ErrInvalidQuery) ||
		errors.Is(err, domain.ErrInvalidItem) ||
		errors.Is(err, domain.ErrInvalidSource) ||
		errors.Is(err, domain.ErrInvalidReviewStatus) ||
		errors.Is(err, domain.ErrInvalidDisplayTitle) ||
		errors.Is(err, ErrInvalidCursor)
}

func isTemporaryUnavailable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func (h *Handler) decodeError(
	ctx context.Context,
	w http.ResponseWriter,
	_ *http.Request,
	err error,
) {
	var maxBytes *http.MaxBytesError
	var invalidContentType *validate.InvalidContentTypeError
	var decodeParams *ogenerrors.DecodeParamsError
	var decodeRequest *ogenerrors.DecodeRequestError
	switch {
	case errors.As(err, &maxBytes):
		h.writeProblem(w, problemFor(ctx,
			http.StatusRequestEntityTooLarge,
			contentapi.ProblemCodePAYLOADTOOLARGE,
			"Payload too large",
			"Request body exceeds 512 KiB",
		))
	case errors.As(err, &invalidContentType):
		h.writeProblem(w, problemFor(ctx,
			http.StatusUnsupportedMediaType,
			contentapi.ProblemCodeUNSUPPORTEDMEDIATYPE,
			"Unsupported media type",
			"Unsupported Content-Type",
		))
	case errors.As(err, &decodeParams), errors.As(err, &decodeRequest):
		h.writeProblem(w, problemFor(ctx,
			http.StatusBadRequest,
			contentapi.ProblemCodeINVALIDREQUEST,
			"Invalid request",
			"Request could not be decoded",
		))
	default:
		h.log.Error(
			"content HTTP server error",
			append([]zap.Field{zap.String("request_id", httpmiddleware.RequestID(ctx))}, logger.ErrorFields(err)...)...,
		)
		h.writeProblem(w, problemFor(ctx,
			http.StatusInternalServerError,
			contentapi.ProblemCodeINTERNALERROR,
			"Internal server error",
			"An unexpected error occurred",
		))
	}
}
