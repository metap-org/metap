package web

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/kit/standard"
)

func TestATypedOperationLogsItsRequestWithTheCause(t *testing.T) {
	var lines bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	r := router.New()
	r.Use(httpx.GenerateRequestIDs)
	huma.Register(
		newAPI(r),
		huma.Operation{OperationID: "fails", Method: http.MethodGet, Path: "/fails"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, apiErr(errors.New("no disk")) },
	)
	request, answer := httptest.NewRequest(http.MethodGet, "/fails", nil), httptest.NewRecorder()
	request.Header.Set(standard.HeaderRequestID, "the-request")
	r.ServeHTTP(answer, request)
	require.Equal(t, http.StatusInternalServerError, answer.Code)
	require.Contains(
		t,
		lines.String(),
		`msg="internal error" request_id=the-request error="no disk"`,
	)
	require.NotContains(t, answer.Body.String(), "disk")
}
