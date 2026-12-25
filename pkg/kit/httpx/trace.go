package httpx

import (
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// statusCapturingWriter records the status code written so Trace can log it after the handler
// returns — net/http has no built-in response hook.
type statusCapturingWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCapturingWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap is for http.ResponseController.
func (w *statusCapturingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Trace logs one structured access-log line per request, with the ids GenerateRequestIDs put in the context and what
// was found out about the request on the way (package logs), such as its tenant. Must run inside (after)
// GenerateRequestIDs in the middleware chain.
//
// LOG_REQUESTS says which: "all" (default), "failed" for those with a status of 500 or more, or "none".
func Trace(next http.Handler) http.Handler {
	least := 0
	switch env.String("LOG_REQUESTS", "all") {
	case "none":
		return next
	case "failed":
		least = http.StatusInternalServerError
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusCapturingWriter{
			ResponseWriter: w,
			status:         http.StatusOK,
		}
		ctx, found := logs.Collect(r.Context())
		next.ServeHTTP(sw, r.WithContext(ctx))
		if sw.status < least {
			return
		}

		line := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", sw.status),
			slog.Int64(standard.LogLatencyMs, time.Since(start).Milliseconds()),
		}
		if ids, _ := CurrentRequestIDs(ctx); ids.TraceID != "" {
			line = append(line, slog.String("legacy_trace_id", ids.TraceID))
		}
		if trace, ok := CurrentTrace(ctx); ok {
			line = append(line, slog.String(standard.LogSpanID, trace.SpanID))
		}
		// What was found out wins, such as a path without its secrets.
		for _, field := range found() {
			line = slices.DeleteFunc(line, func(own slog.Attr) bool { return own.Key == field.Key })
			line = append(line, field)
		}
		slog.LogAttrs(ctx, slog.LevelInfo, "request completed", line...)
	})
}
