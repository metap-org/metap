//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
)

// Roadmap 113 sign-in flows: one person in two tenants picks a tenant, switches without a
// password, and changing the password kills every older session while handing back a fresh one.
func TestLoginTenantChoiceSwitchAndPasswordChange(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	acme, beta := uuid.New(), uuid.New()
	email := uuid.NewString() + "@example.com"
	a, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: acme, Email: email, Password: "first-password"})
	require.NoError(t, err)
	b, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: beta, Email: email, Password: "second-password"})
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM metadata.users WHERE id = $1", a.IdentityID)
	})

	state, _ := newTestAppState(t, pool, httpTestEntity())
	base := startTestServer(t, state, nil)
	login := func(body map[string]any) (*http.Response, map[string]any) {
		res := doRequest(t, "POST", base+"/auth/login", "", body)
		return res, decodeJSON(t, res)
	}

	res, body := login(map[string]any{"email": email, "password": "wrong-password"})
	require.Equal(t, 401, res.StatusCode)

	// Two accounts, one per tenant: the password picks the account when no tenant is named.
	res, body = login(map[string]any{"email": email, "password": "first-password"})
	require.Equal(t, 200, res.StatusCode)
	assert.Equal(t, acme.String(), body["data"].(map[string]any)["tenantId"])

	res, body = login(map[string]any{"email": email, "password": "first-password", "tenantId": uuid.New()})
	require.Equal(t, 401, res.StatusCode, "no account there")
	res, body = login(map[string]any{"email": email, "password": "first-password", "tenantId": beta})
	require.Equal(t, 401, res.StatusCode, "the other tenant's password does not open this one")

	res, body = login(map[string]any{"email": email, "password": "second-password", "tenantId": beta})
	require.Equal(t, 200, res.StatusCode)
	betaToken := body["data"].(map[string]any)["token"].(string)
	me := decodeJSON(t, doRequest(t, "GET", base+"/auth/me", betaToken, nil))["data"].(map[string]any)
	assert.Equal(t, b.ID.String(), me["userId"])

	// There is no switching tenant: the person signs in to the other one.
	res, body = login(map[string]any{"email": email, "password": "first-password", "tenantId": acme})
	require.Equal(t, 200, res.StatusCode)
	acmeToken := body["data"].(map[string]any)["token"].(string)
	me = decodeJSON(t, doRequest(t, "GET", base+"/auth/me", acmeToken, nil))["data"].(map[string]any)
	assert.Equal(t, a.ID.String(), me["userId"])
	assert.Equal(t, acme.String(), me["tenantId"])

	res = doRequest(t, "POST", base+"/auth/password", acmeToken, map[string]any{"currentPassword": "nope", "newPassword": "second-password"})
	require.Equal(t, 400, res.StatusCode)
	res = doRequest(t, "POST", base+"/auth/password", acmeToken, map[string]any{"currentPassword": "first-password", "newPassword": "short"})
	require.Equal(t, 400, res.StatusCode)
	// iat has whole-second precision: make every token so far strictly older than the change.
	time.Sleep(1100 * time.Millisecond)
	res = doRequest(t, "POST", base+"/auth/password", acmeToken, map[string]any{"currentPassword": "first-password", "newPassword": "second-password"})
	require.Equal(t, 200, res.StatusCode)
	freshToken := decodeJSON(t, res)["data"].(map[string]any)["token"].(string)

	res = doRequest(t, "GET", base+"/auth/me", freshToken, nil)
	assert.Equal(t, 200, res.StatusCode, "the session the change handed back works")
	res = doRequest(t, "GET", base+"/auth/me", acmeToken, nil)
	require.Equal(t, 401, res.StatusCode, "every older session of the account is revoked")
	assert.Equal(t, "session_revoked", decodeJSON(t, res)["error"].(map[string]any)["code"])
	res = doRequest(t, "GET", base+"/auth/me", betaToken, nil)
	assert.Equal(t, 200, res.StatusCode, "the account in the other tenant is a different one")

	res, _ = login(map[string]any{"email": email, "password": "first-password", "tenantId": acme})
	assert.Equal(t, 401, res.StatusCode)
	res, _ = login(map[string]any{"email": email, "password": "second-password", "tenantId": acme})
	assert.Equal(t, 200, res.StatusCode)

	// A disabled membership: its session stops working, and sign-in there is refused.
	require.NoError(t, identity.SetMemberStatus(ctx, pool, acme, a.ID, identity.StatusDisabled, time.Now()))
	res = doRequest(t, "GET", base+"/auth/me", freshToken, nil)
	require.Equal(t, 401, res.StatusCode)
	assert.Equal(t, "account_disabled", decodeJSON(t, res)["error"].(map[string]any)["code"])
	res, _ = login(map[string]any{"email": email, "password": "second-password", "tenantId": acme})
	assert.Equal(t, 403, res.StatusCode)
}

// A front proxy that resolved the tenant from the host passes it as X-Tenant-ID; it picks the account
// when the body names no tenant.
func TestLoginTakesTheTenantFromTheHeader(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	acme, beta := uuid.New(), uuid.New()
	email := uuid.NewString() + "@example.com"
	_, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: acme, Email: email, Password: "same-password-1"})
	require.NoError(t, err)
	b, _, err := identity.AddMember(ctx, pool, identity.NewMember{TenantID: beta, Email: email, Password: "same-password-1"})
	require.NoError(t, err)
	state, _ := newTestAppState(t, pool, httpTestEntity())
	base := startTestServer(t, state, nil)

	payload := `{"email":"` + email + `","password":"same-password-1"}`
	req, err := http.NewRequest("POST", base+"/auth/login", strings.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", beta.String())
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, 200, res.StatusCode)
	data := decodeJSON(t, res)["data"].(map[string]any)
	assert.Equal(t, beta.String(), data["tenantId"])
	me := decodeJSON(t, doRequest(t, "GET", base+"/auth/me", data["token"].(string), nil))["data"].(map[string]any)
	assert.Equal(t, b.ID.String(), me["userId"])
}
