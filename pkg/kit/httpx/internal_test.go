package httpx

import (
	"context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestRequireSecretAndInternalClient(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(
			w,
			http.StatusOK,
			map[string]any{"data": map[string]any{"n": r.URL.Query().Get("n")}},
		)
	})
	srv := httptest.NewServer(RequireSecret("s3cret")(ok))
	defer srv.Close()

	var out struct{ N string }
	err := NewInternalClient(srv.URL, "s3cret", time.Second).
		GetData(context.Background(), "/x", url.Values{"n": {"7"}}, &out)
	require.NoError(t, err, "with the secret")
	assert.Equal(t, "7", out.N)
	for _, secret := range []string{"", "wrong"} {
		err := NewInternalClient(srv.URL, secret, time.Second).
			GetData(context.Background(), "/x", nil, &out)
		require.Error(t, err, "secret %q must be refused", secret)
	}
	unset := httptest.NewServer(RequireSecret("")(ok))
	defer unset.Close()
	resp, err := http.Get(unset.URL)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode,
		"no secret configured must be 503")
}
