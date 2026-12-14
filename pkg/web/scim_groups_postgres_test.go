//go:build integration

package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/admin/apikeys"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/internal/admin/users"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/testkit"
)

// SCIM Groups are the tenant's roles: an identity provider creates one, fills it, empties it and
// removes it, and every member change goes through the admin service's own rules.
func TestSCIMGroupsAreRoles(t *testing.T) {
	pool := httpTestPool(t)
	state, _ := newTestState(t, pool, httpTestEntity())
	idCfg := admin.IdentityConfig{
		Shared:    pool,
		Router:    state.Router,
		Audit:     audit.NewPostgresStore(pool),
		PublicURL: "http://portal.test",
	}
	state.Identity = &idCfg
	base := startTestServer(t, state, nil)

	tenant := uuid.New()
	owner, _, err := identity.AddMember(context.Background(), pool, identity.NewMember{
		TenantID: tenant,
		Email:    "admin@acme.io",
		Password: "password-1",
	})
	require.NoError(t, err)
	testkit.SeedRole(t, pool, tenant, owner.ID, "admin")
	userSvc := admin.NewUserService(idCfg)
	keys := apikeys.New(
		apikeys.NewPgAPIKeyRepository(idCfg.Shared),
		kernel.StoreAuditor{Store: idCfg.Audit},
		idCfg.APIKeyMaxDays,
		nil,
	)
	asAdmin := kernel.WithCaller(context.Background(), &permission.RequestContext{
		TenantID: tenant.String(),
		UserID:   owner.ID.String(),
		Roles:    []string{"admin"},
		HasRoles: true,
	})
	sa, err := userSvc.CreateServiceAccount(
		asAdmin,
		&users.CreateServiceAccountRequest{Name: "idp"},
	)
	require.NoError(t, err)
	_, err = userSvc.AssignRole(asAdmin, &users.RoleRequest{Id: sa.Id, Role: "admin"})
	require.NoError(t, err)
	key, err := keys.Create(asAdmin, &apikeys.CreateApiKeyRequest{
		UserId:        sa.Id,
		Name:          "scim",
		ExpiresInDays: 30,
	})
	require.NoError(t, err)

	call := func(method, path, body string) (int, map[string]any) {
		req, err := http.NewRequest(method, base+"/scim/v2"+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+key.Token)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return res.StatusCode, out
	}
	memberValues := func(group map[string]any) []string {
		var out []string
		for _, m := range group["members"].([]any) {
			out = append(out, m.(map[string]any)["value"].(string))
		}
		return out
	}
	invite := func(email string) string {
		code, u := call("POST", "/Users", `{"userName":"`+email+`","displayName":"x"}`)
		require.Equal(t, 201, code, "%v", u)
		return u["id"].(string)
	}
	carol, dave := invite("carol@acme.io"), invite("dave@acme.io")
	holds := func(id, role string) bool {
		u, err := userSvc.Get(asAdmin, &users.UserIdRequest{Id: id})
		require.NoError(t, err)
		for _, r := range u.Roles {
			if r == role {
				return true
			}
		}
		return false
	}

	// The provider learns about groups.
	code, types := call("GET", "/ResourceTypes", "")
	require.Equal(t, 200, code)
	assert.EqualValues(t, 2, types["totalResults"])

	// Create an empty group = an empty role.
	code, group := call("POST", "/Groups", `{"displayName":"analyst"}`)
	require.Equal(t, 201, code, "%v", group)
	gid := group["id"].(string)
	assert.Equal(t, "analyst", group["displayName"])
	assert.Empty(t, memberValues(group))
	code, _ = call("POST", "/Groups", `{"displayName":"analyst"}`)
	assert.Equal(t, 409, code, "a role with that name exists")
	code, bad := call("POST", "/Groups", `{"displayName":"Engineering Team"}`)
	assert.Equal(t, 400, code, "%v", bad)

	// Add members; again is a no-op.
	code, group = call("PATCH", "/Groups/"+gid,
		`{"Operations":[{"op":"add","path":"members","value":[{"value":"`+carol+`"}]}]}`)
	require.Equal(t, 200, code, "%v", group)
	assert.Equal(t, []string{carol}, memberValues(group))
	assert.True(t, holds(carol, "analyst"))
	code, group = call(
		"PATCH",
		"/Groups/"+gid,
		`{"Operations":[{"op":"add","path":"members","value":[{"value":"`+carol+`"},{"value":"`+dave+`"}]}]}`,
	)
	require.Equal(t, 200, code)
	assert.ElementsMatch(t, []string{carol, dave}, memberValues(group))

	// Remove one by the filter path, then replace the list.
	code, group = call("PATCH", "/Groups/"+gid,
		`{"Operations":[{"op":"remove","path":"members[value eq \"`+carol+`\"]"}]}`)
	require.Equal(t, 200, code)
	assert.Equal(t, []string{dave}, memberValues(group))
	assert.False(t, holds(carol, "analyst"))
	code, group = call("PUT", "/Groups/"+gid,
		`{"displayName":"analyst","members":[{"value":"`+carol+`"}]}`)
	require.Equal(t, 200, code)
	assert.Equal(t, []string{carol}, memberValues(group))
	assert.False(t, holds(dave, "analyst"))

	// Find it by name, list them all; a group is not renamed.
	code, found := call("GET", `/Groups?filter=displayName%20eq%20%22analyst%22`, "")
	require.Equal(t, 200, code)
	assert.EqualValues(t, 1, found["totalResults"])
	code, all := call("GET", "/Groups", "")
	require.Equal(t, 200, code)
	assert.GreaterOrEqual(
		t,
		int(all["totalResults"].(float64)),
		2,
		"analyst and the built-in admin",
	)
	code, _ = call("GET", `/Groups?filter=displayName%20co%20%22a%22`, "")
	assert.Equal(t, 400, code)
	code, _ = call("PATCH", "/Groups/"+gid,
		`{"Operations":[{"op":"replace","path":"displayName","value":"other"}]}`)
	assert.Equal(t, 400, code)

	// The admin rules still apply: the owner keeps the admin role even when the provider removes it.
	code, adminGroups := call("GET", `/Groups?filter=displayName%20eq%20%22admin%22`, "")
	require.Equal(t, 200, code)
	adminGroup := adminGroups["Resources"].([]any)[0].(map[string]any)
	code, refused := call("PATCH", "/Groups/"+adminGroup["id"].(string),
		`{"Operations":[{"op":"remove","path":"members[value eq \"`+owner.ID.String()+`\"]"}]}`)
	assert.GreaterOrEqual(t, code, 400, "%v", refused)
	assert.True(t, holds(owner.ID.String(), "admin"))

	// A role somebody holds cannot be deleted; an empty one can.
	code, _ = call("DELETE", "/Groups/"+gid, "")
	assert.Equal(t, 409, code)
	code, _ = call("PATCH", "/Groups/"+gid, `{"Operations":[{"op":"remove","path":"members"}]}`)
	require.Equal(t, 200, code)
	code, _ = call("DELETE", "/Groups/"+gid, "")
	assert.Equal(t, 204, code)
	code, _ = call("GET", "/Groups/"+gid, "")
	assert.Equal(t, 404, code)
}
