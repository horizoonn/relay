package contentv1

import (
	"errors"
	"io"
	"net/http"

	"github.com/ogen-go/ogen/middleware"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"

	"github.com/horizoonn/relay/content/internal/usecase/processing"
)

const maxJSONBodyBytes = 512 << 10

func requestIDMiddleware(next http.Handler) http.Handler {
	return httpmiddleware.RequestIDs(httpmiddleware.PrivateResponses(next))
}

func (h *Handler) browserSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"__Host-relay_access", httpmiddleware.CSRFCookieName} {
			if len(r.CookiesNamed(name)) > 1 {
				h.writeProblem(w, problemFor(
					r.Context(),
					http.StatusBadRequest,
					contentapi.ProblemCodeINVALIDREQUEST,
					"Invalid request",
					"Duplicate authentication cookies",
				))
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(withBrowserRequest(r.Context(), r)))
	})
}

func bodyLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func processingBodyMiddleware(
	req middleware.Request,
	next middleware.Next,
) (middleware.Response, error) {
	if req.OperationName == contentapi.RetryItemProcessingOperation && req.Raw.Body != nil {
		var first [1]byte
		if _, err := io.ReadFull(req.Raw.Body, first[:]); !errors.Is(err, io.EOF) {
			return middleware.Response{}, processing.ErrInvalidRequest
		}
	}
	return next(req)
}
