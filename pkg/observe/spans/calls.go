package spans

import (
	"log/slog"
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// Calls makes a span of each request that a client with it sends to service, until its answer begins. next is nil for
// http.DefaultTransport. MetricsRegistry.Calls has it already.
func Calls(service string, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return calls{service: service, next: next}
}

type calls struct {
	service string
	next    http.RoundTripper
}

func (c calls) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, span := Start(
		r.Context(),
		Client,
		"call "+c.service,
		slog.String("http.request.method", r.Method),
	)
	if span == nil {
		return c.next.RoundTrip(r)
	}
	r = r.Clone(ctx)
	// Only those that were to hear of the trace, and not any stranger.
	if r.Header.Get(standard.HeaderTraceparent) != "" {
		httpx.AttachTraceContext(ctx, r)
	}
	answer, err := c.next.RoundTrip(r)
	problem := ""
	switch {
	case err != nil:
		problem = "no answer"
		span.Set(slog.String(standard.LogError, err.Error()))
	default:
		span.Set(slog.Int("http.response.status_code", answer.StatusCode))
		if answer.StatusCode >= http.StatusInternalServerError {
			problem = answer.Status
		}
	}
	span.End(problem)
	return answer, err
}
