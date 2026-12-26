package spans_test

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/metap-org/metap/pkg/observe/spans/spanstest"
)

// BenchmarkRequest is the cost of the spans of a request with ten statements.
func BenchmarkRequest(b *testing.B) {
	request := func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ctx := httpx.WithTraceContext(b.Context(), httpx.TraceContextFromHeaders(http.Header{}))
			ctx, span := spans.Enter(ctx, spans.Server, "GET /")
			for range 10 {
				spans.Past(
					ctx,
					spans.Client,
					"select",
					time.Now(),
					slog.String("db.query.text", "SELECT 1"),
				)
			}
			span.End("")
		}
	}
	b.Run("off", request)
	b.Run("quick", func(b *testing.B) {
		b.Setenv("TRACE_PARTS_MS", "100")
		spanstest.Record(b, "shop")
		request(b)
	})
	b.Run("on", func(b *testing.B) {
		spanstest.Record(b, "shop")
		request(b)
	})
}
