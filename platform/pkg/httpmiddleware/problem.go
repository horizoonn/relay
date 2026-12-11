package httpmiddleware

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"strings"

	"go.uber.org/zap"

	"github.com/horizoonn/relay/platform/pkg/logger"
)

func ProblemTypeURN(code string) url.URL {
	return url.URL{
		Scheme: "urn",
		Opaque: "relay:problem:" + strings.ToLower(strings.ReplaceAll(code, "_", "-")),
	}
}

func WriteProblem(
	w http.ResponseWriter,
	status int,
	requestID string,
	retryAfter string,
	payload any,
	log *zap.Logger,
) {
	body, err := json.Marshal(payload, jsontext.EscapeForHTML(true))
	if err != nil {
		if log != nil {
			log.Error(
				"encode Problem JSON failed",
				append([]zap.Field{zap.String("request_id", requestID)}, logger.ErrorFields(err)...)...,
			)
		}
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	if requestID != "" {
		w.Header().Set("X-Request-ID", requestID)
	}
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		if log != nil {
			log.Debug(
				"write Problem JSON failed",
				append([]zap.Field{zap.String("request_id", requestID)}, logger.ErrorFields(err)...)...,
			)
		}
	}
}
