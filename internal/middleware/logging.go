package middleware

import (
	"log/slog"
	"net/http"
	"time"
)

// statusRecorder wraps http.ResponseWriter to capture the written status code.
// The default is 200 because http.ResponseWriter implicitly sends 200 on Write.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(statusCode int) {
	if r.written {
		return
	}
	r.written = true
	r.status = statusCode
	r.ResponseWriter.WriteHeader(statusCode)
}

// Unwrap exposes the wrapped ResponseWriter so http.ResponseController can
// reach through to optional interfaces on the underlying connection
// (Hijacker, deadline setters). Without this, the WebSocket chat upgrade
// silently fails when the request goes through the Logger middleware.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// Logger is an HTTP middleware that logs method, path, status code, and elapsed time
// for every request using structured logging (log/slog).
func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start).Round(time.Microsecond),
		)
	})
}
