package observe_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/observe"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/web/middleware"
)

func TestAroundGivesASmallProgramWhatAServiceHas(t *testing.T) {
	var lines bytes.Buffer
	before := slog.Default()
	slog.SetDefault(logs.New(&lines))
	t.Cleanup(func() { slog.SetDefault(before) })

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	metrics, views, tenant := middleware.NewMetricsRegistry(), &atomic.Int64{}, uuid.New()
	views.Add(3)
	observe.Counts(
		metrics,
		"views_total",
		"Views.",
		"kind",
		map[string]*atomic.Int64{"shown": views},
	)
	client := &http.Client{Transport: metrics.Calls("other", nil)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := tenantctx.With(r.Context(), tenant)
		answer, err := client.Get(other.URL)
		if err == nil {
			err = answer.Body.Close()
		}
		if err != nil {
			slog.ErrorContext(ctx, "no answer", "error", err)
		}
		_, _ = io.WriteString(w, "thing")
	})
	handler := observe.Around(mux, metrics, 10)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Request-Id", "the-request")
		handler.ServeHTTP(w, r)
		return w
	}

	require.Equal(t, "the-request", get("/things/7").Header().Get("X-Request-Id"))
	line := lines.String()
	require.Contains(t, line, `path="GET /things/{id}"`)
	require.NotContains(t, line, "/things/7", "a path may have a secret in it")
	require.Contains(t, line, "request_id=the-request")
	require.Contains(t, line, "tenant_id="+tenant.String(), "what the handler found out")
	require.Equal(t, 1, strings.Count(line, "request_id="))
	require.Equal(t, 1, strings.Count(line, " trace_id="))

	other.Close()
	lines.Reset()
	get("/things/8")
	require.Contains(t, lines.String(), `msg="no answer"`)

	measured := get("/metrics").Body.String()
	require.Contains(t, measured, `views_total{kind="shown"} 3`)
	require.Contains(
		t,
		measured,
		`metap_call_duration_seconds_count{service="other",status="418"} 1`,
	)
	require.Contains(
		t,
		measured,
		`metap_call_duration_seconds_count{service="other",status="none"} 1`,
	)
	require.Contains(t, measured, "metap_build_info{")
}

func TestServeStillAnswersForAWhileAfterItWasTold(t *testing.T) {
	t.Setenv("SHUTDOWN_DELAY_SECONDS", "1")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := free.Addr().String()
	require.NoError(t, free.Close())

	var stopping atomic.Bool
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	metrics := middleware.NewMetricsRegistry()
	go func() {
		ended <- observe.Serve(ctx, observe.Program{
			Addr:     addr,
			Handler:  observe.Around(http.NewServeMux(), metrics, 0),
			Metrics:  metrics,
			Checks:   map[string]func(context.Context) error{"store": func(context.Context) error { return nil }},
			Stopping: &stopping,
		})
	}()
	answers := func() bool {
		answer, err := http.Get("http://" + addr + "/metrics")
		if err != nil {
			return false
		}
		defer answer.Body.Close() //nolint:errcheck
		body, _ := io.ReadAll(answer.Body)
		return strings.Contains(string(body), `metap_dependency_up{name="store"} 1`)
	}
	require.Eventually(t, answers, 5*time.Second, 20*time.Millisecond)

	stop()
	require.Eventually(t, stopping.Load, time.Second, 5*time.Millisecond)
	require.True(t, answers())
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("it does not stop")
	}
	require.False(t, answers())
}
