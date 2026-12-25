package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

func TestOneRequestTooManyIsRefusedAndTheOthersGoOn(t *testing.T) {
	began, goOn := make(chan struct{}), make(chan struct{})
	handler := httpx.AtOnce(2)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			began <- struct{}{}
			<-goOn
		}
	}))
	ask := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	done := make(chan int)
	for range 2 {
		go func() { done <- ask("/slow").Code }()
		<-began
	}
	refused := ask("/")
	require.Equal(t, http.StatusServiceUnavailable, refused.Code)
	require.Equal(t, "1", refused.Header().Get("Retry-After"))
	require.Contains(t, refused.Body.String(), "too_busy")
	require.Equal(t, http.StatusOK, ask("/health").Code)
	close(goOn)
	require.Equal(t, http.StatusOK, <-done)
	require.Equal(t, http.StatusOK, <-done)
	require.Equal(t, http.StatusOK, ask("/").Code)
}

func TestAPanicGivesItsPlaceBack(t *testing.T) {
	handler := httpx.AtOnce(
		1,
	)(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("no") }),
	)
	for range 2 {
		require.PanicsWithValue(t, "no", func() {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		})
	}
}
