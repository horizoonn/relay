package deliveryv1

import (
	"context"
	"net/http"

	"github.com/horizoonn/relay/platform/pkg/httpmiddleware"
	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"
)

func problemFor(
	ctx context.Context,
	status int,
	code deliveryapi.ProblemCode,
	detail string,
) *deliveryapi.ProblemStatusCodeWithHeaders {
	id := httpmiddleware.RequestID(ctx)
	return &deliveryapi.ProblemStatusCodeWithHeaders{
		StatusCode: status,
		XRequestID: id,
		Response: deliveryapi.Problem{
			Type:      httpmiddleware.ProblemTypeURN(string(code)),
			Status:    status,
			Code:      code,
			Title:     http.StatusText(status),
			Detail:    detail,
			RequestID: id,
		},
	}
}

func (s *server) protocolError(
	ctx context.Context,
	w http.ResponseWriter,
	_ *http.Request,
	err error,
) {
	s.writeProblem(w, s.NewError(ctx, err))
}

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.writeProblem(w, problemFor(r.Context(), http.StatusNotFound, deliveryapi.ProblemCodeROUTENOTFOUND, "Route not found."))
}

func (s *server) methodNotAllowed(w http.ResponseWriter, r *http.Request, allowed string) {
	w.Header().Set("Allow", allowed)
	s.writeProblem(
		w,
		problemFor(
			r.Context(),
			http.StatusMethodNotAllowed,
			deliveryapi.ProblemCodeMETHODNOTALLOWED,
			"Method not allowed for this route.",
		),
	)
}

func (s *server) writeProblem(
	w http.ResponseWriter,
	problem *deliveryapi.ProblemStatusCodeWithHeaders,
) {
	httpmiddleware.WriteProblem(w, problem.StatusCode, problem.XRequestID, "", &problem.Response, s.log)
}
