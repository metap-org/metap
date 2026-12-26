package observe_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/observe"
	"github.com/metap-org/metap/pkg/observe/spans/spanstest"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/web/middleware"
)

func TestARequestHasASpanAndASlowMeasureNamesItsTrace(t *testing.T) {
	sent := spanstest.Record(t, "shop")
	t.Setenv("TRACE_SLOW_MS", "1")
	tenant := uuid.New()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(_ http.ResponseWriter, r *http.Request) {
		tenantctx.With(r.Context(), tenant)
		time.Sleep(2 * time.Millisecond)
	})
	mux.HandleFunc("GET /broken", func(http.ResponseWriter, *http.Request) { panic("no") })
	mux.HandleFunc("GET /listen", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /ready", func(http.ResponseWriter, *http.Request) {})
	handler := observe.Around(mux, middleware.NewMetricsRegistry(), 0)
	get := func(path string) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		r.Header.Set("Accept", "application/openmetrics-text")
		handler.ServeHTTP(w, r)
		body, _ := io.ReadAll(w.Body)
		return string(body)
	}
	get("/things/a-secret")
	get("/broken")
	get("/listen")
	get("/ready")
	get("/nothing")
	measured := get("/metrics")

	all := sent()
	require.Len(t, all, 4)
	require.Equal(t, "GET /things/{id}", all[0].Name)
	require.Equal(t, tenant.String(), all[0].Fields["tenant_id"])
	require.NotEmpty(t, all[0].Fields["request_id"])
	require.Contains(t, measured, `# {trace_id="`+all[0].Trace+`"}`)
	require.Equal(t, "GET /broken", all[1].Name)
	require.True(t, all[1].Failed)
	require.Equal(t, "GET /listen", all[2].Name)
	require.Equal(t, "GET unmatched", all[3].Name)
	require.NotContains(t, get("/metrics"), "trace_id", "without a store the format is the old one")
	require.False(t, strings.Contains(get("/metrics"), "# EOF"))
}
