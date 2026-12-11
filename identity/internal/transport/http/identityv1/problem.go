package identityv1

import (
	"context"
	"net/http"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/identity/v1"
)

func problemFor(
	ctx context.Context,
	status int,
	code identityapi.ProblemCode,
	title, detail string,
) *identityapi.ProblemStatusCodeWithHeaders {
	requestID := httpmiddleware.RequestID(ctx)
	return &identityapi.ProblemStatusCodeWithHeaders{
		StatusCode: status,
		XRequestID: requestID,
		Response: identityapi.Problem{
			Type:      httpmiddleware.ProblemTypeURN(string(code)),
			Status:    status,
			Code:      code,
			Title:     title,
			Detail:    detail,
			RequestID: requestID,
		},
	}
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.writeProblem(w, problemFor(
		r.Context(),
		http.StatusNotFound,
		identityapi.ProblemCodeROUTENOTFOUND,
		"Route not found",
		"Route not found",
	))
}

func (h *Handler) methodNotAllowed(w http.ResponseWriter, r *http.Request, allowed string) {
	w.Header().Set("Allow", allowed)
	h.writeProblem(w, problemFor(
		r.Context(),
		http.StatusMethodNotAllowed,
		identityapi.ProblemCodeMETHODNOTALLOWED,
		"Method not allowed",
		"Method not allowed",
	))
}

func (h *Handler) writeProblem(
	w http.ResponseWriter,
	problem *identityapi.ProblemStatusCodeWithHeaders,
) {
	retryAfter, _ := problem.RetryAfter.Get()
	httpmiddleware.WriteProblem(w, problem.StatusCode, problem.XRequestID, retryAfter, &problem.Response, h.log)
}
