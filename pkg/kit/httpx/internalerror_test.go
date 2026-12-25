package httpx

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/standard"
)

func TestAnInternalErrorNamesItsRequest(t *testing.T) {
	var lines bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	handler := GenerateRequestIDs(
		RequestContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			InternalErrorResponse(w, errors.New("no disk"))
			out := httptest.NewRequest(http.MethodGet, "/", nil)
			AttachRequestIDs(r.Context(), out)
			require.Equal(t, "the-request", out.Header.Get(standard.HeaderRequestID))
			require.NotEmpty(t, out.Header.Get(standard.HeaderTraceparent))
		})),
	)
	request, answer := httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder()
	request.Header.Set(standard.HeaderRequestID, "the-request")
	handler.ServeHTTP(answer, request)
	require.Contains(
		t,
		lines.String(),
		`msg="internal error" request_id=the-request error="no disk"`,
	)
	require.Contains(t, answer.Body.String(), `"requestId":"the-request"`)
	require.NotContains(t, answer.Body.String(), "disk")
}
