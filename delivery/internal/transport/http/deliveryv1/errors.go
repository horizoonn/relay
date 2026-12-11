package deliveryv1

import (
	"context"
	"errors"
	"net/http"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/validate"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func (s *server) NewError(
	ctx context.Context,
	err error,
) *deliveryapi.ProblemStatusCodeWithHeaders {
	status, code, detail := classify(ctx, err)
	if status >= http.StatusInternalServerError {
		fields := append(
			[]zap.Field{
				zap.String("request_id", httpmiddleware.RequestID(ctx)),
				zap.String("code", string(code)),
			},
			logger.ErrorFields(err)...,
		)
		s.log.Warn("delivery request failed", fields...)
	}
	return problemFor(ctx, status, code, detail)
}

func classify(ctx context.Context, err error) (int, deliveryapi.ProblemCode, string) {
	var security *ogenerrors.SecurityError
	var params *ogenerrors.DecodeParamsError
	var request *ogenerrors.DecodeRequestError
	var maxBytes *http.MaxBytesError
	var invalidType *validate.InvalidContentTypeError
	switch {
	case errors.Is(err, errStreamLimit):
		return http.StatusTooManyRequests, deliveryapi.ProblemCodeTOOMANYREQUESTS, "Too many active Delivery streams."
	case errors.Is(err, errStreamOrigin):
		return http.StatusForbidden, deliveryapi.ProblemCodeFORBIDDEN, "Open the Delivery stream from the configured origin."
	case errors.Is(err, errForbidden):
		return http.StatusForbidden, deliveryapi.ProblemCodeFORBIDDEN, "CSRF validation failed."
	case errors.Is(err, errUnauthenticated):
		return http.StatusUnauthorized, deliveryapi.ProblemCodeUNAUTHENTICATED, "Authentication is required."
	case errors.As(err, &security):
		if _, authenticated := accessFromContext(ctx); authenticated {
			return http.StatusForbidden, deliveryapi.ProblemCodeFORBIDDEN, "CSRF validation failed."
		}
		return http.StatusUnauthorized, deliveryapi.ProblemCodeUNAUTHENTICATED, "Authentication is required."
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, deliveryapi.ProblemCodeNOTFOUND, "The requested resource is unavailable."
	case errors.Is(err, domain.ErrTransition):
		return http.StatusConflict, deliveryapi.ProblemCodeINVALIDTRANSITION, "The action is unavailable in the current delivery state."
	case errors.Is(err, domain.ErrClientLimit):
		return http.StatusConflict, deliveryapi.ProblemCodeCLIENTLIMITREACHED, "Revoke an active client before registering another."
	case errors.Is(err, domain.ErrKeyConflict):
		return http.StatusConflict, deliveryapi.ProblemCodeIDEMPOTENCYKEYREUSED, "The key was used for a different request."
	case errors.Is(err, errShuttingDown), errors.Is(err, domain.ErrContentUnavailable), errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable, deliveryapi.ProblemCodeSERVICEUNAVAILABLE, "The service is temporarily unavailable."
	case errors.As(err, &maxBytes):
		return http.StatusRequestEntityTooLarge, deliveryapi.ProblemCodePAYLOADTOOLARGE, "The request body exceeds 4 KiB."
	case errors.As(err, &invalidType):
		return http.StatusUnsupportedMediaType, deliveryapi.ProblemCodeUNSUPPORTEDMEDIATYPE, "Use the media type specified in the API contract."
	case errors.Is(err, domain.ErrInvalid), errors.As(err, &params), errors.As(err, &request):
		return http.StatusBadRequest, deliveryapi.ProblemCodeINVALIDREQUEST, "The request could not be validated."
	default:
		return http.StatusInternalServerError, deliveryapi.ProblemCodeINTERNALERROR, "An unexpected error occurred."
	}
}
