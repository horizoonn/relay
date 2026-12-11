package deliveryv1

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

func TestClassifyProblemCodes(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   deliveryapi.ProblemCode
	}{
		{
			name:       "stream limit",
			err:        errStreamLimit,
			wantStatus: http.StatusTooManyRequests,
			wantCode:   deliveryapi.ProblemCodeTOOMANYREQUESTS,
		},
		{
			name:       "shutting down",
			err:        errShuttingDown,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   deliveryapi.ProblemCodeSERVICEUNAVAILABLE,
		},
		{
			name:       "content unavailable",
			err:        domain.ErrContentUnavailable,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   deliveryapi.ProblemCodeSERVICEUNAVAILABLE,
		},
		{
			name:       "deadline exceeded",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   deliveryapi.ProblemCodeSERVICEUNAVAILABLE,
		},
		{
			name:       "not found",
			err:        domain.ErrNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   deliveryapi.ProblemCodeNOTFOUND,
		},
		{
			name:       "transition conflict",
			err:        domain.ErrTransition,
			wantStatus: http.StatusConflict,
			wantCode:   deliveryapi.ProblemCodeINVALIDTRANSITION,
		},
		{
			name:       "client limit",
			err:        domain.ErrClientLimit,
			wantStatus: http.StatusConflict,
			wantCode:   deliveryapi.ProblemCodeCLIENTLIMITREACHED,
		},
		{
			name:       "idempotency reuse",
			err:        domain.ErrKeyConflict,
			wantStatus: http.StatusConflict,
			wantCode:   deliveryapi.ProblemCodeIDEMPOTENCYKEYREUSED,
		},
		{
			name:       "invalid request",
			err:        domain.ErrInvalid,
			wantStatus: http.StatusBadRequest,
			wantCode:   deliveryapi.ProblemCodeINVALIDREQUEST,
		},
		{
			name:       "internal fallback",
			err:        errors.New("boom"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   deliveryapi.ProblemCodeINTERNALERROR,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, code, _ := classify(t.Context(), tc.err)
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("classify(%v) = (%d, %q), want (%d, %q)", tc.err, status, code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}
