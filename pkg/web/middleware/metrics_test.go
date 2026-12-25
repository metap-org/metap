package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func page(m *MetricsRegistry) string {
	out := httptest.NewRecorder()
	m.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return out.Body.String()
}

func TestAPlainMuxNamesItsRoutes(t *testing.T) {
	m, mux := NewMetricsRegistry(), http.NewServeMux()
	mux.HandleFunc("GET /shops/{shop}", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/any", func(http.ResponseWriter, *http.Request) {})
	handler := m.Middleware(mux)
	for _, path := range []string{"/shops/a", "/shops/b", "/any", "/nothing"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	text := page(m)
	require.Contains(
		t,
		text,
		`http_requests_total{method="GET",route="GET /shops/{shop}",status="200"} 2`,
	)
	require.Contains(t, text, `http_requests_total{method="GET",route="/any",status="200"} 1`)
	require.Contains(t, text, `http_requests_total{method="GET",route="unmatched",status="404"} 1`)
}

func TestWatchTellsWhatIsAway(t *testing.T) {
	m := NewMetricsRegistry()
	var away atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.Watch(ctx, time.Millisecond, map[string]func(context.Context) error{
		"storage": func(context.Context) error {
			if away.Load() {
				return errors.New("no answer")
			}
			return nil
		},
		// One that hangs does not keep the others.
		"broker": func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	shows := func(line string) func() bool {
		return func() bool { return strings.Contains(page(m), line+"\n") }
	}
	require.Eventually(
		t,
		shows(`metap_dependency_up{name="storage"} 1`),
		time.Second,
		time.Millisecond,
	)
	away.Store(true)
	require.Eventually(
		t,
		shows(`metap_dependency_up{name="storage"} 0`),
		time.Second,
		time.Millisecond,
	)
	away.Store(false)
	require.Eventually(
		t,
		shows(`metap_dependency_up{name="storage"} 1`),
		time.Second,
		time.Millisecond,
	)
}
