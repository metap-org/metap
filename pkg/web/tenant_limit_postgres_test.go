//go:build integration

package web_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

// A tenant that sends too much is refused, and only it. A header that names it changes nothing, or anybody
// could use up its requests.
func TestATenantOverItsRequestsIsRefusedAlone(t *testing.T) {
	pool := httpTestPool(t)
	state, key := newTestState(t, pool, httpTestEntity())
	loud, quiet := uuid.New(), uuid.New()
	registry := tenancy.NewMemoryRegistry()
	for id, limits := range map[uuid.UUID]map[string]int64{
		loud:  {tenancy.LimitRequestsPerSecond: 1},
		quiet: nil,
	} {
		registry.Set(id, tenancy.TenantRouting{
			Status:   tenancy.StatusActive,
			Strategy: tenancy.SchemaStrategy("public"),
			Limits:   limits,
		})
	}
	state.Router = tenancy.NewRouterForRegistry(pool, registry, secrets.NewMemoryStore())
	base := startTestServer(t, state, nil)
	ask := func(tenant uuid.UUID) (int, string, string) {
		token, err := jwks.MintRSAJWT(key, tenant, uuid.New(), 3600)
		require.NoError(t, err)
		res := doRequest(t, "GET", base+"/metadata/entity-access", token, nil)
		body := decodeJSON(t, res)
		code := ""
		if refused, ok := body["error"].(map[string]any); ok {
			code, _ = refused["code"].(string)
		}
		return res.StatusCode, code, res.Header.Get("Retry-After")
	}

	for range 10 {
		req := doRequestAs(t, base+"/metadata/entity-access", loud)
		require.Equal(t, 401, req, "nobody signed in")
	}
	refused := 0
	started := time.Now()
	for range 12 {
		status, code, after := ask(loud)
		if status == 429 {
			refused++
			assert.Equal(t, "too_many_requests", code)
			assert.Equal(t, "1", after)
			continue
		}
		assert.Equal(t, 200, status)
	}
	// Five at once and one more for each second.
	assert.GreaterOrEqual(t, refused, 7-int(time.Since(started).Seconds()+1))
	assert.LessOrEqual(t, refused, 7)
	for range 12 {
		status, _, _ := ask(quiet)
		assert.Equal(t, 200, status, "the service has no limit of its own here")
	}
}

// doRequestAs sends no credential, only the header that names a tenant.
func doRequestAs(t *testing.T, url string, tenant uuid.UUID) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	req.Header.Set(web.HeaderTenantID, tenant.String())
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	return res.StatusCode
}
