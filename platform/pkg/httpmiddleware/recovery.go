package httpmiddleware

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"

	"go.uber.org/zap"
)

func Recovery(log *zap.Logger, next http.Handler, failed http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := &statusWriter{
			ResponseWriter: w,
		}
		defer func(r *http.Request) {
			value := recover()
			if value == nil {
				return
			}
			if err, ok := value.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(http.ErrAbortHandler)
			}
			log.Error("HTTP handler panicked",
				zap.String("request_id", RequestID(r.Context())),
				zap.String("error_kind", "panic"),
				zap.Strings("frames", sanitizedFrames(3, 8)),
			)
			if response.status != 0 {
				panic(http.ErrAbortHandler)
			}
			failed(response, r)
		}(r)
		next.ServeHTTP(response, r)
	})
}

func sanitizedFrames(skip, limit int) []string {
	pcs := make([]uintptr, limit)
	n := runtime.Callers(skip, pcs)
	if n == 0 {
		return nil
	}
	frames := runtime.CallersFrames(pcs[:n])
	out := make([]string, 0, n)
	for {
		frame, more := frames.Next()
		out = append(out, fmt.Sprintf("%s (%s:%d)", frame.Function, filepath.Base(frame.File), frame.Line))
		if !more {
			break
		}
	}
	return out
}
