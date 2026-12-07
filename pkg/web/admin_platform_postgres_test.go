//go:build integration

// E2E tests for the admin/platform surface: cron jobs, dashboards, preferences, platform and
// tenant configuration, and users (typed operations and route modules) — a real web.BuildRouter server, bound to a
// real socket, hit with real HTTP requests and real JWTs, against real Postgres. Reuses the
// pool/key/entity/server helpers already defined in http_server_postgres_test.go.
package web_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/jwks"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

func TestAdminUsersRolesAndPoliciesLifecycle(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	adminUserID := uuid.New()

	if _, err := pool.Exec(
		ctx,
		"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'admin')",
		adminUserID,
	); err != nil {
		require.FailNow(t, fmt.Sprint(err))
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_policies")
		pool.Exec(context.Background(), "DELETE FROM meta_user_roles")
		pool.Exec(context.Background(), "DELETE FROM meta_users")
	})

	state, privPEM := newTestState(t, pool, httpTestEntity())
	adminToken, err := jwks.MintRSAJWT(privPEM, tenantID, adminUserID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	// Users and roles are typed operations (ops_admin.go, adminapi); this route is a plain handler.
	newUser, err := identity.CreateUser(ctx, pool, tenantID, "new-user@example.com", "hunter2")
	require.NoError(t, err)
	newUserID := newUser.ID.String()
	for _, gone := range []string{"/admin/users", "/users"} {
		res := doRequest(t, "GET", base+gone, adminToken, nil)
		require.Equal(t, http.StatusNotFound, res.StatusCode, "%s is not a route", gone)
	}

	// invalidate-context is a no-op 204 even with nothing cached
	invalidateRes := doRequest(
		t,
		"POST",
		base+"/admin/users/"+newUserID+"/context/invalidate",
		adminToken,
		nil,
	)
	require.Equal(t, 204, invalidateRes.StatusCode, "got %d", invalidateRes.StatusCode)

	// create a policy directly
	createPolicyRes := doRequest(t, "POST", base+"/admin/policies", adminToken, map[string]any{
		"entity": "test.orders", "action": "read", "roles": []string{"viewer"},
	})
	require.Equal(t, 201, createPolicyRes.StatusCode, "got %d", createPolicyRes.StatusCode)
	policyCreated := decodeJSON(t, createPolicyRes)
	policyData := policyCreated["data"].(map[string]any)
	policyID := policyData["id"].(string)
	// The shape the portal reads: a nullable field/condition stay present as null, roles list, effect and
	// subject are words.
	for _, k := range []string{"id", "tenantId", "entity", "action", "field", "subject", "roles", "condition", "createdBy", "effect"} {
		require.Contains(t, policyData, k)
	}
	require.Nil(t, policyData["field"])
	require.Nil(t, policyData["condition"])
	require.Equal(t, []any{"viewer"}, policyData["roles"])
	require.Equal(t, "allow", policyData["effect"])
	require.Equal(t, "context", policyData["subject"])

	// seed-defaults bulk-creates one policy per known action
	seedRes := doRequest(
		t,
		"POST",
		base+"/admin/policies/seed-defaults",
		adminToken,
		map[string]any{
			"entity": "test.other_entity", "roles": []string{"member"},
		},
	)
	require.Equal(t, 201, seedRes.StatusCode, "got %d", seedRes.StatusCode)
	seeded := decodeJSON(t, seedRes)
	require.Len(
		t,
		seeded["data"].([]any),
		5,
		"expected one policy per known action (5), got %d",
		len(seeded["data"].([]any)),
	)

	// seed-defaults with an empty roles list is rejected
	badSeedRes := doRequest(
		t,
		"POST",
		base+"/admin/policies/seed-defaults",
		adminToken,
		map[string]any{
			"entity": "test.other_entity", "roles": []string{},
		},
	)
	require.Equal(t, 400, badSeedRes.StatusCode, "got %d", badSeedRes.StatusCode)

	// list policies for an entity
	listPoliciesRes := doRequest(
		t,
		"GET",
		base+"/admin/policies?entity=test.orders",
		adminToken,
		nil,
	)
	require.Equal(t, 200, listPoliciesRes.StatusCode, "got %d", listPoliciesRes.StatusCode)

	// the matrix sync replaces every basic-shaped policy for an entity in one call
	matrixRes := doRequest(t, "PUT", base+"/admin/policies/matrix", adminToken, map[string]any{
		"entity": "test.matrix_entity",
		"grants": []map[string]any{
			{
				"role":   "admin",
				"action": "read",
			},
			{"role": "member", "action": "read"},
			{"role": "member", "action": "update"},
		},
	})
	require.Equal(t, 200, matrixRes.StatusCode, "got %d", matrixRes.StatusCode)
	matrixResult := decodeJSON(t, matrixRes)
	require.Len(t, matrixResult["data"].([]any), 3, "got %v", matrixResult["data"])
	// an unknown action in a matrix grant is rejected
	badMatrixRes := doRequest(t, "PUT", base+"/admin/policies/matrix", adminToken, map[string]any{
		"entity": "test.matrix_entity",
		"grants": []map[string]any{{"role": "member", "action": "fly"}},
	})
	require.Equal(t, 400, badMatrixRes.StatusCode, "got %d", badMatrixRes.StatusCode)

	// explain reports whether the admin bypass or an actual policy allows the action
	explainRes := doRequest(t, "POST", base+"/admin/policies/explain", adminToken, map[string]any{
		"entity": "test.matrix_entity", "action": "read",
	})
	require.Equal(t, 200, explainRes.StatusCode, "got %d", explainRes.StatusCode)
	explained := decodeJSON(t, explainRes)
	require.Equal(
		t,
		true,
		explained["data"].(map[string]any)["allowed"],
		"got %v",
		explained["data"],
	)

	// delete the first policy
	deletePolicyRes := doRequest(t, "DELETE", base+"/admin/policies/"+policyID, adminToken, nil)
	require.Equal(t, 204, deletePolicyRes.StatusCode, "got %d", deletePolicyRes.StatusCode)

	// a non-admin (no role at all) is forbidden from every admin route
	plainUserID := uuid.New()
	plainToken, err := jwks.MintRSAJWT(privPEM, tenantID, plainUserID, 3600)
	require.NoError(t, err)
	forbiddenRes := doRequest(t, "GET", base+"/admin/policies", plainToken, nil)
	require.Equal(t, 403, forbiddenRes.StatusCode, "got %d", forbiddenRes.StatusCode)
}

func TestCronJobLifecycleAndValidation(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	adminUserID := uuid.New()

	if _, err := pool.Exec(
		ctx,
		"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'admin')",
		adminUserID,
	); err != nil {
		require.FailNow(t, fmt.Sprint(err))
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_cron_job_runs")
		pool.Exec(context.Background(), "DELETE FROM meta_cron_jobs")
		pool.Exec(context.Background(), "DELETE FROM meta_user_roles")
	})

	state, privPEM := newTestState(t, pool, httpTestEntity())
	adminToken, err := jwks.MintRSAJWT(privPEM, tenantID, adminUserID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	// an unknown targetType is rejected
	badRes := doRequest(t, "POST", base+"/admin/cron-jobs", adminToken, map[string]any{
		"name": "Bad Job", "targetType": "not_a_real_type", "targetConfig": map[string]any{},
	})
	require.Equal(t, 400, badRes.StatusCode, "got %d", badRes.StatusCode)

	// schedule trigger with no cronExpr is rejected
	noCronRes := doRequest(t, "POST", base+"/admin/cron-jobs", adminToken, map[string]any{
		"name":         "Bad Job",
		"targetType":   "webhook",
		"targetConfig": map[string]any{"url": "https://example.com"},
	})
	require.Equal(t, 400, noCronRes.StatusCode, "got %d", noCronRes.StatusCode)

	// create a real job
	createRes := doRequest(t, "POST", base+"/admin/cron-jobs", adminToken, map[string]any{
		"name":         "Nightly Webhook",
		"triggerType":  "schedule",
		"cronExpr":     "*/5 * * * *",
		"timezone":     "UTC",
		"targetType":   "webhook",
		"targetConfig": map[string]any{"url": "https://example.com/hook"},
	})
	if createRes.StatusCode != 201 {
		require.FailNow(
			t,
			fmt.Sprintf("got %d: %v", createRes.StatusCode, decodeJSON(t, createRes)),
		)
	}
	created := decodeJSON(t, createRes)
	createdData := created["data"].(map[string]any)
	jobID := createdData["id"].(string)
	require.Equal(t, "outbox", createdData["dispatchMode"], "defaults not applied: %v", createdData)
	require.EqualValues(
		t,
		float64(1),
		createdData["maxAttempts"],
		"defaults not applied: %v",
		createdData,
	)

	// list and get
	listRes := doRequest(t, "GET", base+"/admin/cron-jobs", adminToken, nil)
	require.Equal(t, 200, listRes.StatusCode, "got %d", listRes.StatusCode)
	getRes := doRequest(t, "GET", base+"/admin/cron-jobs/"+jobID, adminToken, nil)
	require.Equal(t, 200, getRes.StatusCode, "got %d", getRes.StatusCode)

	// update the name only — the effective trigger (unchanged) must still validate
	updateRes := doRequest(
		t,
		"PATCH",
		base+"/admin/cron-jobs/"+jobID,
		adminToken,
		map[string]any{"name": "Renamed Job"},
	)
	require.Equal(t, 200, updateRes.StatusCode, "got %d", updateRes.StatusCode)
	updated := decodeJSON(t, updateRes)
	require.Equal(
		t,
		"Renamed Job",
		updated["data"].(map[string]any)["name"],
		"got %v",
		updated["data"],
	)

	// an update is judged by the job as it would be afterwards
	for _, refused := range []map[string]any{
		{"targetType": "not_a_real_type"},
		{"dispatchMode": "carrier-pigeon"},
		{"maxAttempts": 0},
		{"retryBackoffSeconds": -1},
		{"cronExpr": "not cron"},
		{"timezone": "Nowhere/City"},
		{"triggerType": "on_transition"},
		{"targetType": "steps"},
		{"targetConfig": map[string]any{"credentialId": uuid.NewString()}},
	} {
		res := doRequest(t, "PATCH", base+"/admin/cron-jobs/"+jobID, adminToken, refused)
		require.Equal(t, 400, res.StatusCode, "%v", refused)
	}
	missingRes := doRequest(
		t,
		"PATCH",
		base+"/admin/cron-jobs/"+uuid.NewString(),
		adminToken,
		map[string]any{"cronExpr": "0 1 * * *"},
	)
	require.Equal(t, 404, missingRes.StatusCode)

	// runs list — empty, since nothing has ever claimed/dispatched this job
	runsRes := doRequest(t, "GET", base+"/admin/cron-jobs/"+jobID+"/runs", adminToken, nil)
	require.Equal(t, 200, runsRes.StatusCode, "got %d", runsRes.StatusCode)

	// 404 on a nonexistent job
	notFoundRes := doRequest(
		t,
		"GET",
		base+"/admin/cron-jobs/"+uuid.New().String(),
		adminToken,
		nil,
	)
	require.Equal(t, 404, notFoundRes.StatusCode, "got %d", notFoundRes.StatusCode)

	// delete
	deleteRes := doRequest(t, "DELETE", base+"/admin/cron-jobs/"+jobID, adminToken, nil)
	require.Equal(t, 204, deleteRes.StatusCode, "got %d", deleteRes.StatusCode)
}

func TestDashboardsPersonalAndTenantDefault(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	adminUserID := uuid.New()

	if _, err := pool.Exec(
		ctx,
		"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'admin')",
		adminUserID,
	); err != nil {
		require.FailNow(t, fmt.Sprint(err))
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_dashboard_configs")
		pool.Exec(context.Background(), "DELETE FROM meta_user_roles")
	})

	state, privPEM := newTestState(t, pool, httpTestEntity())
	adminToken, err := jwks.MintRSAJWT(privPEM, tenantID, adminUserID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	// no layout saved yet -> data: null
	emptyRes := doRequest(t, "GET", base+"/dashboards/me", adminToken, nil)
	require.Equal(t, 200, emptyRes.StatusCode, "got %d", emptyRes.StatusCode)
	require.Nil(
		t,
		decodeJSON(t, emptyRes)["data"],
		"expected no personal or tenant-default layout yet",
	)

	// save the tenant default (admin-only)
	saveDefaultRes := doRequest(
		t,
		"PUT",
		base+"/dashboards/tenant-default",
		adminToken,
		map[string]any{
			"layout": map[string]any{"widgets": []string{"revenue"}},
		},
	)
	require.Equal(t, 200, saveDefaultRes.StatusCode, "got %d", saveDefaultRes.StatusCode)

	// now /dashboards/me falls back to the tenant default
	fallbackRes := doRequest(t, "GET", base+"/dashboards/me", adminToken, nil)
	require.Equal(t, 200, fallbackRes.StatusCode, "got %d", fallbackRes.StatusCode)
	fallback := decodeJSON(t, fallbackRes)["data"].(map[string]any)
	require.Nil(
		t,
		fallback["ownerUserId"],
		"the tenant default has no owner, got %v",
		fallback["ownerUserId"],
	)

	// save a personal override
	savePersonalRes := doRequest(t, "PUT", base+"/dashboards/me", adminToken, map[string]any{
		"layout": map[string]any{"widgets": []string{"mine"}},
	})
	require.Equal(t, 200, savePersonalRes.StatusCode, "got %d", savePersonalRes.StatusCode)
	mine := decodeJSON(t, doRequest(t, "GET", base+"/dashboards/me", adminToken, nil))["data"].(map[string]any)
	require.NotNil(t, mine["ownerUserId"], "the personal override must have an owner")

	// a non-admin cannot write the tenant default
	plainUserID := uuid.New()
	plainToken, err := jwks.MintRSAJWT(privPEM, tenantID, plainUserID, 3600)
	require.NoError(t, err)
	forbiddenRes := doRequest(
		t,
		"PUT",
		base+"/dashboards/tenant-default",
		plainToken,
		map[string]any{
			"layout": map[string]any{},
		},
	)
	require.Equal(t, 403, forbiddenRes.StatusCode, "got %d", forbiddenRes.StatusCode)
}

func TestPreferencesGetAndPut(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	userID := uuid.New()

	if _, err := pool.Exec(
		ctx,
		"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'member')",
		userID,
	); err != nil {
		require.FailNow(t, fmt.Sprint(err))
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_user_preferences")
		pool.Exec(context.Background(), "DELETE FROM meta_user_roles")
	})

	state, privPEM := newTestState(t, pool, httpTestEntity())
	token, err := jwks.MintRSAJWT(privPEM, tenantID, userID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	defaultRes := doRequest(t, "GET", base+"/preferences", token, nil)
	require.Equal(t, 200, defaultRes.StatusCode, "got %d", defaultRes.StatusCode)
	if decodeJSON(t, defaultRes)["data"].(map[string]any)["locale"] != "en" {
		require.FailNow(t, fmt.Sprintf("got %v", decodeJSON(t, defaultRes)))
	}

	badRes := doRequest(t, "PUT", base+"/preferences", token, map[string]any{"locale": "xx"})
	require.Equal(t, 400, badRes.StatusCode, "got %d", badRes.StatusCode)

	setRes := doRequest(t, "PUT", base+"/preferences", token, map[string]any{"locale": "vi"})
	require.Equal(t, 200, setRes.StatusCode, "got %d", setRes.StatusCode)
	getRes := doRequest(t, "GET", base+"/preferences", token, nil)
	if decodeJSON(t, getRes)["data"].(map[string]any)["locale"] != "vi" {
		require.FailNow(t, fmt.Sprintf("got %v", decodeJSON(t, getRes)))
	}
}

// A database holds one tenant, so there is no fleet-wide tier to write through the API: the routes are
// gone, and the values every tenant shares (the rate limits, the session cap) are the operator's, so a
// tenant admin cannot write them either.
func TestThereIsNoPlatformConfigTierToWriteThroughTheAPI(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	platformAdminUserID := uuid.New()
	tenantAdminTenantID := uuid.New()
	tenantAdminUserID := uuid.New()
	for _, u := range []struct {
		id   uuid.UUID
		role string
	}{{platformAdminUserID, "platform_admin"}, {tenantAdminUserID, "admin"}} {
		_, err := pool.Exec(
			ctx,
			"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, $2)",
			u.id,
			u.role,
		)
		require.NoError(t, err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM meta_user_roles") })

	state, privPEM := newTestState(t, pool, httpTestEntity())
	require.NoError(t, state.Config.Reload(ctx))
	platformAdminToken, err := jwks.MintRSAJWT(privPEM, uuid.Nil, platformAdminUserID, 3600)
	require.NoError(t, err)
	tenantAdminToken, err := jwks.MintRSAJWT(privPEM, tenantAdminTenantID, tenantAdminUserID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	for _, c := range []struct{ method, path string }{
		{"GET", "/platform/config"}, {"PUT", "/platform/config/auth.sessionTtlSeconds"}, {"DELETE", "/platform/config/auth.sessionTtlSeconds"}} {
		res := doRequest(
			t,
			c.method,
			base+c.path,
			platformAdminToken,
			map[string]any{"value": 7200},
		)
		require.Equal(
			t,
			404,
			res.StatusCode,
			"%s %s: even a platform admin finds nothing here",
			c.method,
			c.path,
		)
	}

	// The process-wide keys are not tenant settings either: refused by name, not silently stored.
	for _, key := range []string{"http.rateLimitPerMillisecond", "auth.sessionAbsoluteMaxSeconds", "cron.webhookAllowPrivateTargets"} {
		res := doRequest(
			t,
			"PUT",
			base+"/admin/config/"+key,
			tenantAdminToken,
			map[string]any{"value": 500},
		)
		require.Equal(t, 403, res.StatusCode, "%s must not be writable by a tenant admin", key)
	}
	res := doRequest(
		t,
		"PUT",
		base+"/admin/config/auth.sessionTtlSeconds",
		tenantAdminToken,
		map[string]any{"value": 7200},
	)
	require.Equal(t, 200, res.StatusCode, "a tenant's own setting still is")
}

func TestTenantConfigListSetResetAndPublicConfig(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	adminUserID := uuid.New()

	if _, err := pool.Exec(
		ctx,
		"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, 'admin')",
		adminUserID,
	); err != nil {
		require.FailNow(t, fmt.Sprint(err))
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM meta_tenant_configs")
		pool.Exec(context.Background(), "DELETE FROM meta_user_roles")
	})

	state, privPEM := newTestState(t, pool, httpTestEntity())
	lifecycle := tenancy.NewMemoryLifecycle()
	state.Lifecycle = lifecycle
	require.NoError(t, state.Config.Reload(ctx))
	adminToken, err := jwks.MintRSAJWT(privPEM, tenantID, adminUserID, 3600)
	require.NoError(t, err)
	base := startTestServer(t, state, nil)

	// list — the fleet default, not yet overridden
	listRes := doRequest(t, "GET", base+"/admin/config", adminToken, nil)
	require.Equal(t, 200, listRes.StatusCode, "got %d", listRes.StatusCode)
	items := decodeJSON(t, listRes)["data"].([]any)
	foundTheme, foundSecret := false, false
	for _, item := range items {
		m := item.(map[string]any)
		switch m["key"] {
		case "theme.primaryColor":
			foundTheme = true
			require.Equal(t, false, m["overridden"], "got %v", m)
			require.Equal(t, true, m["public"], "got %v", m)
			require.Equal(t, false, m["secret"], "got %v", m)
		case "cron.webhookAuthorization":
			foundSecret = true
			require.Equal(
				t,
				true,
				m["secret"],
				"a secret key is flagged so clients show it write-only: %v",
				m,
			)
		}
	}
	require.True(t, foundTheme, "expected theme.primaryColor in the tenant view")
	require.True(t, foundSecret, "expected cron.webhookAuthorization in the tenant view")

	// a platform-tier key is not writable by a tenant admin
	platformKeyRes := doRequest(
		t,
		"PUT",
		base+"/admin/config/http.rateLimitBurst",
		adminToken,
		map[string]any{"value": 5},
	)
	require.Equal(t, 403, platformKeyRes.StatusCode, "got %d", platformKeyRes.StatusCode)

	// set a public branding key
	setThemeRes := doRequest(
		t,
		"PUT",
		base+"/admin/config/theme.primaryColor",
		adminToken,
		map[string]any{"value": "#336699"},
	)
	require.Equal(t, 200, setThemeRes.StatusCode, "got %d", setThemeRes.StatusCode)
	require.Equal(
		t,
		true,
		decodeJSON(t, setThemeRes)["data"].(map[string]any)["overridden"],
		"expected overridden: true after setting it",
	)

	// an invalid color is rejected
	badColorRes := doRequest(
		t,
		"PUT",
		base+"/admin/config/theme.primaryColor",
		adminToken,
		map[string]any{"value": "not-a-color"},
	)
	require.Equal(t, 422, badColorRes.StatusCode, "got %d", badColorRes.StatusCode)

	secretRes := doRequest(
		t,
		"PUT",
		base+"/admin/config/cron.webhookAuthorization",
		adminToken,
		map[string]any{"value": "Bearer x"},
	)
	require.Equal(t, 403, secretRes.StatusCode, "got %d", secretRes.StatusCode)

	// public config with no Host header, or one that maps to no tenant, serves the fleet
	// defaults — never this tenant's own override.
	noHostRes, err := http.Get(base + "/public/config")
	require.NoError(t, err)
	noHostItems := decodeJSON(t, noHostRes)["data"].([]any)
	for _, item := range noHostItems {
		m := item.(map[string]any)
		require.False(
			t,
			m["key"] == "theme.primaryColor" && m["value"] != "",
			"expected the fleet default (empty) for an unmapped request, got %v",
			m["value"],
		)
	}

	// register this tenant's hostname, then request with that Host header
	lifecycle.SetHostname("tenant.example.test", tenantID)
	req, err := http.NewRequest("GET", base+"/public/config", nil)
	require.NoError(t, err)
	req.Host = "tenant.example.test"
	withHostRes, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	withHostItems := decodeJSON(t, withHostRes)["data"].([]any)
	foundOverride := false
	for _, item := range withHostItems {
		m := item.(map[string]any)
		if m["key"] == "theme.primaryColor" {
			require.Equal(t, "#336699", m["value"], "got %v", m["value"])
			foundOverride = true
		}
		// a non-public key must never appear, even though it was overridden
		require.NotEqual(
			t,
			"auth.sessionTtlSeconds",
			m["key"],
			"a non-public key leaked through /public/config",
		)
	}
	require.True(
		t,
		foundOverride,
		"expected this tenant's branding override once its hostname resolves",
	)

	// reset back to the fleet default
	resetRes := doRequest(t, "DELETE", base+"/admin/config/theme.primaryColor", adminToken, nil)
	require.Equal(t, 200, resetRes.StatusCode, "got %d", resetRes.StatusCode)
	require.Equal(
		t,
		false,
		decodeJSON(t, resetRes)["data"].(map[string]any)["overridden"],
		"expected overridden: false after reset",
	)
}

// The platform_admin role is the tenancy service's: a route behind the tenant admin gate refuses it whatever
// tenant the token names, the nil one included. Only the "admin" role gets through.
func TestThePlatformRoleDoesNotOpenTheTenantAdminGate(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenantID := uuid.New()
	adminUserID, platformUserID := uuid.New(), uuid.New()
	for _, u := range []struct {
		id   uuid.UUID
		role string
	}{{adminUserID, "admin"}, {platformUserID, "platform_admin"}} {
		_, err := pool.Exec(
			ctx,
			"INSERT INTO meta_user_roles (user_id, role) VALUES ($1, $2)",
			u.id,
			u.role,
		)
		require.NoError(t, err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM meta_user_roles") })

	state, privPEM := newTestState(t, pool, httpTestEntity())
	require.NoError(t, state.Config.Reload(ctx))
	probe := func(r *router.Router, st *web.State) {
		web.AccessGroups(
			r,
			st,
		).Admin.Get(
			"/admin/probe",
			func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := &http.Server{Handler: web.BuildRouter(state, nil, probe)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	base := "http://" + listener.Addr().String()

	adminToken, _ := jwks.MintRSAJWT(privPEM, tenantID, adminUserID, 3600)
	require.Equal(
		t,
		204,
		doRequest(t, "GET", base+"/admin/probe", adminToken, nil).StatusCode,
		"the tenant admin passes",
	)
	for _, tenant := range []uuid.UUID{uuid.Nil, tenantID} {
		token, _ := jwks.MintRSAJWT(privPEM, tenant, platformUserID, 3600)
		res := doRequest(t, "GET", base+"/admin/probe", token, nil)
		require.Equal(
			t,
			403,
			res.StatusCode,
			"platform_admin in tenant %s must not pass the admin gate, got %d",
			tenant,
			res.StatusCode,
		)
	}
}
