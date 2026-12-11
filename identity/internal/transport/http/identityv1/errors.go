package identityv1

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/ogen-go/ogen/ogenerrors"
	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/platform/pkg/ratelimit"
	"github.com/horizoonn/relay/shared/pkg/openapi/identity/v1"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/password"
	"github.com/horizoonn/relay/identity/internal/usecase/account"
	"github.com/horizoonn/relay/identity/internal/usecase/auth"
	"github.com/horizoonn/relay/identity/internal/usecase/session"
)

type problemSpec struct {
	status int
	code   identityapi.ProblemCode
	title  string
	detail string
}

func (h *Handler) NewError(
	ctx context.Context,
	err error,
) *identityapi.ProblemStatusCodeWithHeaders {
	spec := describeError(err)
	if spec.status >= http.StatusInternalServerError {
		fields := logger.ErrorFields(err)
		switch {
		case errors.Is(err, ratelimit.ErrUnavailable):
			fields = []zap.Field{zap.String("error_kind", "redis_unavailable")}
		case errors.Is(err, password.ErrBusy):
			fields = []zap.Field{zap.String("error_kind", "password_capacity")}
		}
		h.log.Error("identity HTTP request failed", append([]zap.Field{
			zap.String("request_id", httpmiddleware.RequestID(ctx)),
			zap.Int("status", spec.status),
		}, fields...)...)
	}

	problem := problemFor(ctx, spec.status, spec.code, spec.title, spec.detail)
	if exceeded, ok := errors.AsType[*ratelimit.ExceededError](err); ok {
		seconds := max(1, int(math.Ceil(exceeded.RetryAfter.Seconds())))
		problem.RetryAfter = identityapi.NewOptString(strconv.Itoa(seconds))
	}
	if errors.Is(err, password.ErrBusy) {
		problem.RetryAfter = identityapi.NewOptString("1")
	}
	return problem
}

func describeError(err error) problemSpec {
	var securityError *ogenerrors.SecurityError
	var exceeded *ratelimit.ExceededError
	switch {
	case errors.As(err, &exceeded):
		return problemSpec{
			status: http.StatusTooManyRequests,
			code:   identityapi.ProblemCodeRATELIMITED,
			title:  "Too many requests",
			detail: "Request rate exceeded; retry later",
		}
	case errors.Is(err, ratelimit.ErrUnavailable), errors.Is(err, password.ErrBusy):
		return problemSpec{
			status: http.StatusServiceUnavailable,
			code:   identityapi.ProblemCodeSERVICEUNAVAILABLE,
			title:  "Service unavailable",
			detail: "Request cannot be processed right now",
		}
	case errors.Is(err, session.ErrSessionNotFound):
		return problemSpec{
			status: http.StatusNotFound,
			code:   identityapi.ProblemCodeSESSIONNOTFOUND,
			title:  "Session not found",
			detail: "Session not found",
		}
	case errors.Is(err, session.ErrInvalidQuery):
		return problemSpec{
			status: http.StatusBadRequest,
			code:   identityapi.ProblemCodeINVALIDREQUEST,
			title:  "Invalid request",
			detail: "Invalid session query",
		}
	case errors.Is(err, session.ErrCSRF):
		return problemSpec{
			status: http.StatusForbidden,
			code:   identityapi.ProblemCodeFORBIDDEN,
			title:  "Forbidden",
			detail: "CSRF token is invalid",
		}
	case errors.Is(err, session.ErrRefreshConflict):
		return problemSpec{
			status: http.StatusConflict,
			code:   identityapi.ProblemCodeREFRESHCONFLICT,
			title:  "Refresh conflict",
			detail: "Refresh credential was already used; retry with the current cookie",
		}
	case errors.Is(err, session.ErrUnauthenticated), errors.As(err, &securityError):
		return problemSpec{
			status: http.StatusUnauthorized,
			code:   identityapi.ProblemCodeUNAUTHENTICATED,
			title:  "Unauthenticated",
			detail: "Authentication required",
		}
	case errors.Is(err, account.ErrInvalidToken):
		return problemSpec{
			status: http.StatusBadRequest,
			code:   identityapi.ProblemCodeINVALIDTOKEN,
			title:  "Invalid token",
			detail: "Token is invalid, expired or already used",
		}
	case errors.Is(err, auth.ErrEmailNotVerified):
		return problemSpec{
			status: http.StatusForbidden,
			code:   identityapi.ProblemCodeEMAILNOTVERIFIED,
			title:  "Email not verified",
			detail: "Confirm your email before signing in",
		}
	case errors.Is(err, auth.ErrInvalidCredentials):
		return problemSpec{
			status: http.StatusUnauthorized,
			code:   identityapi.ProblemCodeINVALIDCREDENTIALS,
			title:  "Invalid credentials",
			detail: "Invalid email or password",
		}
	case errors.Is(err, domain.ErrEmailAlreadyRegistered):
		return problemSpec{
			status: http.StatusConflict,
			code:   identityapi.ProblemCodeREGISTRATIONCONFLICT,
			title:  "Registration conflict",
			detail: "Unable to register this account",
		}
	case errors.Is(err, domain.ErrInvalidEmail), errors.Is(err, password.ErrInvalidPassword):
		return problemSpec{
			status: http.StatusBadRequest,
			code:   identityapi.ProblemCodeINVALIDREQUEST,
			title:  "Invalid request",
			detail: "Email or password does not satisfy registration requirements",
		}
	default:
		return problemSpec{
			status: http.StatusInternalServerError,
			code:   identityapi.ProblemCodeINTERNALERROR,
			title:  "Internal server error",
			detail: "An unexpected error occurred",
		}
	}
}

func (h *Handler) decodeError(
	ctx context.Context,
	w http.ResponseWriter,
	_ *http.Request,
	err error,
) {
	var maxBytes *http.MaxBytesError
	var decodeParams *ogenerrors.DecodeParamsError
	var decodeRequest *ogenerrors.DecodeRequestError
	switch {
	case errors.As(err, &maxBytes):
		h.writeProblem(w, problemFor(
			ctx,
			http.StatusRequestEntityTooLarge,
			identityapi.ProblemCodePAYLOADTOOLARGE,
			"Payload too large",
			"Request body exceeds 4 KiB",
		))
	case errors.As(err, &decodeParams), errors.As(err, &decodeRequest):
		h.writeProblem(w, problemFor(
			ctx,
			http.StatusBadRequest,
			identityapi.ProblemCodeINVALIDREQUEST,
			"Invalid request",
			"Request could not be decoded",
		))
	default:
		h.writeProblem(w, h.NewError(ctx, err))
	}
}
