package httpx_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

func TestLogRequestsSaysWhichRequestsGetALine(t *testing.T) {
	for which, want := range map[string]map[string]bool{
		"":       {"/fine": true, "/broken": true},
		"failed": {"/fine": false, "/broken": true},
		"none":   {"/fine": false, "/broken": false},
	} {
		t.Run(which, func(t *testing.T) {
			t.Setenv("LOG_REQUESTS", which)
			var lines bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(before) })
			handler := httpx.Trace(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/broken" {
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			for path, logged := range want {
				lines.Reset()
				handler.ServeHTTP(
					httptest.NewRecorder(),
					httptest.NewRequest(http.MethodGet, path, nil),
				)
				require.Equal(t, logged, lines.Len() > 0, path)
			}
		})
	}
}
