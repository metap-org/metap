//go:build integration

package web_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/testkit"
)

// The admin of an account gives people roles in it and in what lies in it, through the API, and
// nowhere else.
func TestAScopeAdminManagesWhoIsInTheScope(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Identity = &admin.IdentityConfig{
		Shared: pool,
		Router: state.Router,
		Audit:  audit.NewPostgresStore(pool),
		ScopeParent: func(
			_ context.Context,
			_ uuid.UUID,
			scope permission.ScopeRef,
		) (permission.ScopeRef, error) {
			if scope.Type == "zone_group" && scope.ID == "g1" {
				return permission.ScopeRef{
					Type: "account",
					ID:   "a1",
				}, nil
			}
			return permission.ScopeRef{}, nil
		},
	}
	base := startTestServerWithPublicURL(t, state)
	member := func(email string) *identity.Member {
		m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
			TenantID: tenant,
			Email:    email,
			Password: "Member-Passw0rd!",
		})
		require.NoError(t, err)
		return m
	}
	owner := member("owner@acme.io")
	require.NoError(t, identity.SetOwner(ctx, pool, tenant, owner.ID))
	testkit.SeedRole(t, pool, tenant, owner.ID, "admin")
	testkit.SeedRole(t, pool, tenant, owner.ID, "viewer")
	alice, bob := member("alice@acme.io"), member("bob@acme.io")
	require.NoError(t, rolestore.AssignScopedRole(
		ctx, pool, tenant, alice.ID, permission.ScopedRole{
			Role:      "admin",
			ScopeType: "account",
			ScopeID:   "a1",
		}, nil))
	tokenOf := func(email string) string {
		res := doRequest(t, "POST", base+"/auth/login", "", map[string]any{
			"email":    email,
			"password": "Member-Passw0rd!",
			"tenantId": tenant.String(),
		})
		require.Equal(t, 200, res.StatusCode)
		return decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
	}
	aliceToken, bobToken := tokenOf("alice@acme.io"), tokenOf("bob@acme.io")
	give := func(token, email, scopeType, scopeID string) (int, map[string]any) {
		res := doRequest(t, "POST", base+"/admin/scope-members", token, map[string]any{
			"email":     email,
			"role":      "viewer",
			"scopeType": scopeType,
			"scopeId":   scopeID,
		})
		return res.StatusCode, decodeJSON(t, res)
	}

	status, _ := give(bobToken, "bob@acme.io", "account", "a1")
	assert.Equal(t, 403, status, "someone who administers nothing")
	status, _ = give(aliceToken, "bob@acme.io", "account", "a2")
	assert.Equal(t, 403, status, "another account")
	status, _ = give(aliceToken, "bob@acme.io", "zone_group", "g2")
	assert.Equal(t, 403, status, "a group of another account")
	res := doRequest(t, "GET", base+"/admin/users", aliceToken, nil)
	assert.Equal(t, 403, res.StatusCode, "the workspace's people stay closed")
	res.Body.Close()

	status, body := give(aliceToken, "BOB@acme.io", "zone_group", "g1")
	require.Equal(t, 200, status)
	assert.Equal(t, bob.ID.String(), body["member"].(map[string]any)["userId"])
	status, body = give(aliceToken, "new@acme.io", "account", "a1")
	require.Equal(t, 200, status)
	assert.Equal(t, "invited", body["member"].(map[string]any)["status"])
	assert.Empty(t, body["acceptUrl"])

	res = doRequest(
		t, "GET", base+"/admin/scope-members?scopeType=zone_group&scopeId=g1", aliceToken, nil)
	require.Equal(t, 200, res.StatusCode)
	list := decodeJSON(t, res)
	assert.Len(t, list["members"], 1)
	assert.Contains(t, list["grantableRoles"], "viewer")

	res = doRequest(t, "DELETE", base+"/admin/scope-members/"+bob.ID.String()+
		"/viewer?scopeType=zone_group&scopeId=g1", aliceToken, nil)
	assert.Equal(t, 204, res.StatusCode)
	res.Body.Close()
	held, err := rolestore.ScopedRolesForUser(ctx, pool, tenant, bob.ID)
	require.NoError(t, err)
	assert.Empty(t, held)

	// Another account has proved beta.io, even with its single sign-on switched off.
	id, err := sso.SaveConnection(ctx, pool, &sso.Connection{
		Name:      "Beta",
		Protocol:  sso.ProviderOIDC,
		ScopeType: "account",
		ScopeID:   "a2",
		Oidc:      &sso.OidcConfig{IssuerURL: "https://idp.beta.io"},
	})
	require.NoError(t, err)
	require.NoError(t, sso.SyncDomains(ctx, pool, id, []string{"beta.io"}))
	verifyTestDomain(t, pool, tenant, "beta.io")
	status, body = give(aliceToken, "ann@beta.io", "account", "a1")
	assert.Equal(t, 409, status)
	assert.Equal(t, "member_not_addable", body["error"].(map[string]any)["code"])
}

// Two customers in one tenant: neither sees the other's people through GET /tenant-users.
func TestTenantUsersKeepsCustomersApart(t *testing.T) {
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Identity = &admin.IdentityConfig{
		Shared: pool,
		Router: state.Router,
		Audit:  audit.NewPostgresStore(pool),
		PeopleScopes: func(
			_ context.Context,
			rc *permission.RequestContext,
		) ([]permission.ScopeRef, error) {
			var out []permission.ScopeRef
			for _, sr := range rc.ScopedRoles {
				out = append(out, permission.ScopeRef{
					Type: sr.ScopeType,
					ID:   sr.ScopeID,
				})
			}
			return out, nil
		},
	}
	base := startTestServerWithPublicURL(t, state)
	member := func(email, account string) {
		m, _, err := identity.AddMember(ctx, pool, identity.NewMember{
			TenantID: tenant,
			Email:    email,
			Password: "Member-Passw0rd!",
		})
		require.NoError(t, err)
		if account == "" {
			testkit.SeedRole(t, pool, tenant, m.ID, "viewer")
			return
		}
		require.NoError(t, rolestore.AssignScopedRole(ctx, pool, tenant, m.ID,
			permission.ScopedRole{
				Role:      "viewer",
				ScopeType: "account",
				ScopeID:   account,
			}, nil))
	}
	member("staff@waap.io", "")
	member("a1@acme.io", "acme")
	member("a2@acme.io", "acme")
	member("r1@rival.io", "rival")
	seenBy := func(email, query string) []string {
		res := doRequest(t, "POST", base+"/auth/login", "", map[string]any{
			"email":    email,
			"password": "Member-Passw0rd!",
			"tenantId": tenant.String(),
		})
		require.Equal(t, 200, res.StatusCode)
		token := decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
		res = doRequest(t, "GET", base+"/tenant-users"+query, token, nil)
		require.Equal(t, 200, res.StatusCode)
		var out []string
		for _, u := range decodeJSON(t, res)["users"].([]any) {
			out = append(out, u.(map[string]any)["email"].(string))
		}
		return out
	}
	assert.Equal(t, []string{"a1@acme.io", "a2@acme.io"}, seenBy("a1@acme.io", ""))
	assert.Empty(t, seenBy("a1@acme.io", "?search=rival"), "nor by searching")
	assert.Equal(t, []string{"r1@rival.io"}, seenBy("r1@rival.io", ""))
	assert.Len(t, seenBy("staff@waap.io", ""), 4)
}
