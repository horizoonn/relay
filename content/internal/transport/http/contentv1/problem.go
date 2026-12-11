package contentv1

import (
	"context"
	"net/http"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/content/v1"
)

func problemFor(
	ctx context.Context,
	status int,
	code contentapi.ProblemCode,
	title, detail string,
) *contentapi.ProblemStatusCodeWithHeaders {
	id := httpmiddleware.RequestID(ctx)
	if id == "" {
		id = uuid.New().String()
	}
	return &contentapi.ProblemStatusCodeWithHeaders{
		StatusCode: status,
		XRequestID: id,
		Response: contentapi.Problem{
			Type:      httpmiddleware.ProblemTypeURN(string(code)),
			Title:     title,
			Status:    status,
			Code:      code,
			Detail:    detail,
			RequestID: id,
		},
	}
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.writeProblem(w, problemFor(
		r.Context(),
		http.StatusNotFound,
		contentapi.ProblemCodeROUTENOTFOUND,
		"Route not found",
		"Route not found",
	))
}

func (h *Handler) methodNotAllowed(
	w http.ResponseWriter,
	r *http.Request,
	allowed string,
) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", allowed)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Allow", allowed)
	h.writeProblem(w, problemFor(
		r.Context(),
		http.StatusMethodNotAllowed,
		contentapi.ProblemCodeMETHODNOTALLOWED,
		"Method not allowed",
		"Method not allowed",
	))
}

func (h *Handler) writeProblem(
	w http.ResponseWriter,
	p *contentapi.ProblemStatusCodeWithHeaders,
) {
	retryAfter, _ := p.RetryAfter.Get()
	httpmiddleware.WriteProblem(w, p.StatusCode, p.XRequestID, retryAfter, &p.Response, h.log)
}
