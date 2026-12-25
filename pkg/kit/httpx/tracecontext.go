package httpx

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// TraceContext is W3C Trace Context (https://www.w3.org/TR/trace-context/) propagation — lets this
// service interoperate with a mesh sidecar (Istio/Envoy, Linkerd) without a full OpenTelemetry SDK.
// Ambient via context.Context, so any function called with the request's ctx can read it back via
// CurrentTrace(ctx).
type TraceContext struct {
	TraceID      string // 32 hex chars, fixed for the whole call chain
	ParentSpanID string // caller's own span id, "" if absent/invalid
	SpanID       string // freshly generated for this hop
	Sampled      bool
}

func newTraceID() string {
	return randomHex(16)
}

func newSpanID() string {
	return randomHex(8)
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func allZero(s string) bool {
	for _, c := range s {
		if c != '0' {
			return false
		}
	}
	return true
}

// parseTraceparent parses "version-traceid-parentid-flags", e.g.
// "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01". Only version 00 is defined; an
// all-zero trace-id/parent-id is explicitly invalid per spec.
func parseTraceparent(header string) (traceID, parentID string, sampled bool, ok bool) {
	parts := strings.Split(header, "-")
	if len(parts) != 4 {
		return "", "", false, false
	}
	version, traceID, parentID, flags := parts[0], parts[1], parts[2], parts[3]
	if len(version) != 2 || len(traceID) != 32 || len(parentID) != 16 || len(flags) != 2 {
		return "", "", false, false
	}
	if !isHex(version) || !isHex(traceID) || !isHex(parentID) || !isHex(flags) {
		return "", "", false, false
	}
	if allZero(traceID) || allZero(parentID) {
		return "", "", false, false
	}
	flagsByte, err := hex.DecodeString(flags)
	if err != nil {
		return "", "", false, false
	}
	return traceID, parentID, flagsByte[0]&0x01 != 0, true
}

// ParseTraceContext is a new hop of the call chain that a traceparent names, and false when it is none. It is for a chain
// that did not come over HTTP, such as that of a job.
func ParseTraceContext(traceparent string) (TraceContext, bool) {
	traceID, parentID, sampled, ok := parseTraceparent(traceparent)
	if !ok {
		return TraceContext{}, false
	}
	return TraceContext{
		TraceID:      traceID,
		ParentSpanID: parentID,
		SpanID:       newSpanID(),
		Sampled:      sampled,
	}, true
}

// TraceContextFromHeaders parses the incoming traceparent header if present and well-formed;
// otherwise starts a new root trace.
func TraceContextFromHeaders(h http.Header) TraceContext {
	if tc, ok := ParseTraceContext(h.Get(standard.HeaderTraceparent)); ok {
		return tc
	}
	return TraceContext{
		TraceID: newTraceID(),
		SpanID:  newSpanID(),
		Sampled: true,
	}
}

// ToTraceparentHeader builds the traceparent value to send on an outbound call.
func (c TraceContext) ToTraceparentHeader() string {
	flags := "00"
	if c.Sampled {
		flags = "01"
	}
	return fmt.Sprintf("00-%s-%s-%s", c.TraceID, c.SpanID, flags)
}

type traceContextKey struct{}

// WithTraceContext makes ctx ambient for current()-style lookups via CurrentTrace.
func WithTraceContext(ctx context.Context, tc TraceContext) context.Context {
	ctx = context.WithValue(ctx, traceContextKey{}, tc)
	return logs.With(ctx, slog.String(standard.LogTraceID, tc.TraceID))
}

// CurrentTrace returns the ambient TraceContext, or false outside of WithTraceContext.
func CurrentTrace(ctx context.Context) (TraceContext, bool) {
	tc, ok := ctx.Value(traceContextKey{}).(TraceContext)
	return tc, ok
}

// AttachTraceContext attaches the current request's W3C traceparent to an outbound request, if
// ctx carries one (via WithTraceContext) — a no-op otherwise, e.g. a boot-time or background call
// with no incoming request to propagate from.
func AttachTraceContext(ctx context.Context, req *http.Request) {
	if tc, ok := CurrentTrace(ctx); ok {
		req.Header.Set(standard.HeaderTraceparent, tc.ToTraceparentHeader())
	}
}
