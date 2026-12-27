//go:build integration

package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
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
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/testkit"
)

// saveOidc writes the default OIDC connection (made on first save) with cfg, its email domains being
// the connection's domains, as the settings API does.
func saveOidc(t *testing.T, pool identity.DBTX, cfg *sso.OidcConfig, enabled bool) uuid.UUID {
	t.Helper()
	return saveDefault(t, pool, sso.Connection{
		Name:     "OpenID Connect",
		Protocol: sso.ProviderOIDC,
		Enabled:  enabled,
		Enforced: cfg.Enforced,
		Oidc:     cfg,
	}, cfg.EmailDomains)
}

// saveSaml is saveOidc for SAML, with the tenant's endpoints as the settings API keeps them.
func saveSaml(t *testing.T, pool identity.DBTX, cfg *sso.SamlConfig, enabled bool) uuid.UUID {
	t.Helper()
	keep := *cfg
	keep.TenantURLs = true
	return saveDefault(t, pool, sso.Connection{
		Name:     "SAML",
		Protocol: sso.ProviderSAML,
		Enabled:  enabled,
		Enforced: cfg.Enforced,
		Saml:     &keep,
	}, cfg.EmailDomains)
}

func saveDefault(t *testing.T, pool identity.DBTX, c sso.Connection, domains []string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	cur, err := sso.DefaultConnection(ctx, pool, c.Protocol)
	require.NoError(t, err)
	if cur != nil {
		c.ID = cur.ID
	}
	id, err := sso.SaveConnection(ctx, pool, &c)
	require.NoError(t, err)
	require.NoError(t, sso.SyncDomains(ctx, pool, id, domains))
	return id
}

// linkedMember is the member the default connection of protocol signs subject in as (nil: none).
func linkedMember(
	t *testing.T,
	pool identity.DBTX,
	tenant uuid.UUID,
	protocol, subject string,
) *identity.Member {
	t.Helper()
	ctx := context.Background()
	c, err := sso.DefaultConnection(ctx, pool, protocol)
	require.NoError(t, err)
	require.NotNil(t, c)
	m, err := identity.FindLinkedMember(ctx, pool, tenant, c.ID, subject)
	require.NoError(t, err)
	return m
}

// connectionLogin signs in through /auth/sso/{connection}/start and the shared callback.
func connectionLogin(t *testing.T, base string, connection uuid.UUID) *http.Response {
	t.Helper()
	start := get(t, base+"/auth/sso/"+connection.String()+"/start")
	require.Equal(t, 302, start.StatusCode)
	start.Body.Close()
	authz := get(t, start.Header.Get("Location"))
	require.Equal(t, 302, authz.StatusCode)
	authz.Body.Close()
	return get(t, authz.Header.Get("Location"), start.Cookies()...)
}

// Two providers of one workspace, each owning a domain: an address is routed to its own provider, the
// same subject from both is two people, and one provider cannot sign in an address of the other's.
func TestTwoOidcConnectionsSignInTheirOwnPeople(t *testing.T) {
	okta, entra := startMockIdP(t), startMockIdP(t)
	state, base, tenant, _, pool := setupSSOTenant(t, okta, nil)
	ctx := context.Background()
	oktaID, err := sso.DefaultConnection(ctx, pool, sso.ProviderOIDC)
	require.NoError(t, err)

	ref := secrets.TenantCredentialRef(tenant, uuid.New())
	require.NoError(t, state.Router.Secrets().PutSecret(ctx, ref, "shh"))
	entraID, err := sso.SaveConnection(ctx, pool, &sso.Connection{
		Name:     "Entra",
		Protocol: sso.ProviderOIDC,
		Enabled:  true,
		Oidc: &sso.OidcConfig{
			IssuerURL:         entra.srv.URL,
			ClientID:          "client-1", // what the mock provider issues tokens for
			ClientSecretRef:   ref,
			Scopes:            []string{"openid", "email"},
			DefaultRole:       "viewer",
			PostLoginRedirect: base + "/beta",
		},
	})
	require.NoError(t, err)
	require.NoError(t, sso.SyncDomains(ctx, pool, entraID, []string{"beta.io"}))
	verifyTestDomain(t, pool, tenant, "beta.io")

	res := doRequest(t, "GET", base+"/auth/sso/discover?email=ann@beta.io", "", nil)
	data := decodeJSON(t, res)["data"].(map[string]any)
	assert.Equal(t, entraID.String(), data["connectionId"])
	assert.Equal(t, "Entra", data["connectionName"])
	assert.Equal(t, "/auth/sso/"+entraID.String()+"/start", data["startUrl"])
	res = doRequest(t, "GET", base+"/auth/sso/discover?email=bob@acme.io", "", nil)
	assert.Equal(t, oktaID.ID.String(), decodeJSON(t, res)["data"].(map[string]any)["connectionId"])

	// The same subject at both providers.
	okta.signIn("bob@acme.io", "sub-1")
	cb := connectionLogin(t, base, oktaID.ID)
	require.Equal(t, 302, cb.StatusCode)
	cb.Body.Close()
	entra.signIn("ann@beta.io", "sub-1")
	cb = connectionLogin(t, base, entraID)
	if cb.StatusCode != 302 {
		b, _ := io.ReadAll(cb.Body)
		require.Failf(t, "callback", "%d %s", cb.StatusCode, b)
	}
	cb.Body.Close()
	assert.Equal(t, base+"/beta", cb.Header.Get("Location"), "the connection's own landing page")
	bob, err := identity.FindLinkedMember(ctx, pool, tenant, oktaID.ID, "sub-1")
	require.NoError(t, err)
	ann, err := identity.FindLinkedMember(ctx, pool, tenant, entraID, "sub-1")
	require.NoError(t, err)
	require.NotNil(t, bob)
	require.NotNil(t, ann)
	assert.NotEqual(t, bob.ID, ann.ID, "one subject, two providers, two people")
	assert.Equal(t, "bob@acme.io", bob.Email)
	assert.Equal(t, "ann@beta.io", ann.Email)

	// Entra vouches for an address of Okta's domain: refused, nobody is linked or created.
	entra.signIn("carol@acme.io", "sub-carol")
	cb = connectionLogin(t, base, entraID)
	assert.Equal(t, 403, cb.StatusCode)
	cb.Body.Close()
	_, err = identity.MemberByEmail(ctx, pool, tenant, "carol@acme.io")
	assert.ErrorIs(t, err, identity.ErrNotFound)

	// Bob also signs in through Entra once it owns his domain: the same member, now tied to both.
	require.NoError(t, sso.SyncDomains(ctx, pool, entraID, []string{"beta.io", "acme.io"}))
	entra.signIn("bob@acme.io", "sub-bob-entra")
	cb = connectionLogin(t, base, entraID)
	require.Equal(t, 302, cb.StatusCode)
	cb.Body.Close()
	again, err := identity.FindLinkedMember(ctx, pool, tenant, entraID, "sub-bob-entra")
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, bob.ID, again.ID)

	// A disabled or unknown connection does not start.
	res = get(t, base+"/auth/sso/"+uuid.NewString()+"/start")
	assert.Equal(t, 404, res.StatusCode)
	res.Body.Close()
	res = get(t, base+"/auth/sso/not-an-id/start")
	assert.Equal(t, 400, res.StatusCode)
	res.Body.Close()
}

// A SAML connection made after connections has its own endpoints: metadata, a start through the
// connection, and its own assertion consumer URL. A response for one connection is not accepted at
// another's URL.
func TestASamlConnectionHasItsOwnEndpoints(t *testing.T) {
	idp := startSAMLIdP(t, "")
	base, tenant, _, pool := setupSAMLTenant(t, idp, nil)
	ctx := context.Background()
	old, err := sso.DefaultConnection(ctx, pool, sso.ProviderSAML)
	require.NoError(t, err)

	second := startSAMLIdP(t, "")
	id, err := sso.SaveConnection(ctx, pool, &sso.Connection{
		Name:     "Second",
		Protocol: sso.ProviderSAML,
		Enabled:  true,
		Saml: &sso.SamlConfig{
			IdpMetadataXML: second.metadataXML(t),
			DefaultRole:    "viewer",
		},
	})
	require.NoError(t, err)
	require.NoError(t, sso.SyncDomains(ctx, pool, id, []string{"beta.io"}))
	verifyTestDomain(t, pool, tenant, "beta.io")
	own := base + "/auth/saml/c/" + id.String()
	second.spMetadataURL = own + "/metadata"

	res := get(t, own+"/metadata")
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	assert.Contains(t, string(raw), own+"/acs")
	assert.NotContains(t, string(raw), "/auth/saml/"+tenant.String())

	second.signIn("ann@beta.io")
	form := samlRoundAt(t, base+"/auth/sso/"+id.String()+"/start", second)
	// Posted to the first connection's URL: the state names the second one.
	wrong := postACS(t, base+"/auth/saml/c/"+old.ID.String()+"/acs", form)
	assert.Equal(t, 400, wrong.StatusCode)
	wrong.Body.Close()

	form = samlRoundAt(t, base+"/auth/sso/"+id.String()+"/start", second)
	cb := postACS(t, own+"/acs", form)
	if cb.StatusCode != 302 {
		b, _ := io.ReadAll(cb.Body)
		require.Failf(t, "acs", "%d %s", cb.StatusCode, b)
	}
	cb.Body.Close()
	ann, err := identity.FindLinkedMember(ctx, pool, tenant, id, "ann@beta.io")
	require.NoError(t, err)
	require.NotNil(t, ann)
	assert.Equal(t, []string{"viewer"}, rolesOf(t, pool, tenant, ann.ID))
}

// domainOf is the domain part of an address.
func domainOf(address string) string {
	return address[strings.LastIndex(address, "@")+1:]
}

// The connections API end to end, and enforcement by domain: an enforced connection refuses the
// password of addresses in its verified domains only; the owner and other addresses keep theirs.
func TestConnectionsAPIEnforcesByDomain(t *testing.T) {
	idp := startMockIdP(t)
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Identity = &admin.IdentityConfig{
		Shared:    pool,
		Router:    state.Router,
		Audit:     audit.NewPostgresStore(pool),
		PublicURL: "http://portal.test",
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
	member("ann@acme.io")
	member("bob@gmail.com")
	login := func(email string) *http.Response {
		return doRequest(t, "POST", base+"/auth/login", "", map[string]any{
			"email":    email,
			"password": "Member-Passw0rd!",
			"tenantId": tenant.String(),
		})
	}
	res := login("owner@acme.io")
	require.Equal(t, 200, res.StatusCode)
	token := decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
	status := func(email string) int {
		res := login(email)
		defer res.Body.Close()
		return res.StatusCode
	}

	res = doRequest(t, "POST", base+"/admin/sso/connections", token, map[string]any{
		"name":     "Okta",
		"protocol": "oidc",
		"enabled":  true,
		"enforced": true,
		"oidc": map[string]any{
			"issuerUrl":    idp.srv.URL,
			"clientId":     "client-1",
			"clientSecret": "shh",
		},
	})
	body, _ := io.ReadAll(res.Body)
	require.Equal(t, 200, res.StatusCode, "%s", body)
	assert.NotContains(t, string(body), "shh", "a secret is never shown")
	var created map[string]any
	require.NoError(t, json.Unmarshal(body, &created))
	id := created["id"].(string)

	res = doRequest(t, "POST", base+"/admin/sso/connections/"+id+"/domains", token,
		map[string]any{"domain": "acme.io"})
	require.Equal(t, 200, res.StatusCode)
	domains := decodeJSON(t, res)["domains"].([]any)
	require.Len(t, domains, 1)
	assert.Equal(t, "pending", domains[0].(map[string]any)["status"])
	assert.Equal(t, 200, status("ann@acme.io"), "a domain not proved yet is not enforced")

	verifyTestDomain(t, pool, tenant, "acme.io")
	res = login("ann@acme.io")
	assert.Equal(t, 403, res.StatusCode)
	assert.Equal(t, "sso_required", decodeJSON(t, res)["error"].(map[string]any)["code"])
	assert.Equal(t, 200, status("bob@gmail.com"), "another domain keeps its password")
	assert.Equal(t, 200, status("owner@acme.io"), "the owner keeps the way back in")

	res = doRequest(t, "GET", base+"/auth/sso/discover?email=ann@acme.io", "", nil)
	assert.Equal(t, id, decodeJSON(t, res)["data"].(map[string]any)["connectionId"])

	res = doRequest(t, "GET", base+"/admin/sso/connections", token, nil)
	require.Equal(t, 200, res.StatusCode)
	list := decodeJSON(t, res)["connections"].([]any)
	require.Len(t, list, 1)
	one := list[0].(map[string]any)
	assert.Equal(t, true, one["enforced"])
	assert.Equal(t, true, one["oidc"].(map[string]any)["hasClientSecret"])
	assert.Equal(t, "verified", one["domains"].([]any)[0].(map[string]any)["status"])

	res = doRequest(t, "POST", base+"/admin/sso/connections/"+id+"/test", token, nil)
	require.Equal(t, 200, res.StatusCode)
	assert.Equal(t, true, decodeJSON(t, res)["ok"])

	// Taking the domain away ends its enforcement; the proof stays for later.
	res = doRequest(t, "DELETE", base+"/admin/sso/connections/"+id+"/domains/acme.io", token, nil)
	require.Equal(t, 204, res.StatusCode)
	res.Body.Close()
	assert.Equal(t, 200, status("ann@acme.io"))

	res = doRequest(t, "DELETE", base+"/admin/sso/connections/"+id, token, nil)
	require.Equal(t, 204, res.StatusCode)
	res.Body.Close()
	res = doRequest(t, "GET", base+"/admin/sso/connections/"+id, token, nil)
	assert.Equal(t, 404, res.StatusCode)
	res.Body.Close()
}

// A connection of a scope signs a new person in with roles inside that scope only, and does not take
// over a member whose access reaches beyond it.
func TestAScopedConnectionGivesRolesInsideItsScope(t *testing.T) {
	okta, entra := startMockIdP(t), startMockIdP(t)
	state, base, tenant, _, pool := setupSSOTenant(t, okta, nil)
	ctx := context.Background()
	ref := secrets.TenantCredentialRef(tenant, uuid.New())
	require.NoError(t, state.Router.Secrets().PutSecret(ctx, ref, "shh"))
	id, err := sso.SaveConnection(ctx, pool, &sso.Connection{
		Name:      "Account A1",
		Protocol:  sso.ProviderOIDC,
		Enabled:   true,
		ScopeType: "account",
		ScopeID:   "a1",
		Oidc: &sso.OidcConfig{
			IssuerURL:       entra.srv.URL,
			ClientID:        "client-1",
			ClientSecretRef: ref,
			Scopes:          []string{"openid", "email"},
			DefaultRole:     "viewer",
		},
	})
	require.NoError(t, err)
	require.NoError(t, sso.SyncDomains(ctx, pool, id, []string{"beta.io"}))
	verifyTestDomain(t, pool, tenant, "beta.io")

	entra.signIn("ann@beta.io", "sub-ann")
	cb := connectionLogin(t, base, id)
	if cb.StatusCode != 302 {
		b, _ := io.ReadAll(cb.Body)
		require.Failf(t, "callback", "%d %s", cb.StatusCode, b)
	}
	cb.Body.Close()
	ann, err := identity.FindLinkedMember(ctx, pool, tenant, id, "sub-ann")
	require.NoError(t, err)
	require.NotNil(t, ann)
	assert.Empty(t, rolesOf(t, pool, tenant, ann.ID), "no role across the workspace")
	scoped, err := rolestore.ScopedRolesForUser(ctx, pool, tenant, ann.ID)
	require.NoError(t, err)
	assert.Equal(t, []permission.ScopedRole{{
		Role:      "viewer",
		ScopeType: "account",
		ScopeID:   "a1",
	}}, scoped)

	boss, _, err := identity.AddMember(ctx, pool, identity.NewMember{
		TenantID: tenant,
		Email:    "boss@beta.io",
		Password: "Member-Passw0rd!",
	})
	require.NoError(t, err)
	require.NoError(t, rolestore.AssignRole(ctx, pool, tenant, boss.ID, "admin", nil))
	entra.signIn("boss@beta.io", "sub-boss")
	cb = connectionLogin(t, base, id)
	assert.Equal(t, 403, cb.StatusCode, "a workspace admin is not taken over by a scope's provider")
	cb.Body.Close()
	linked, err := identity.FindLinkedMember(ctx, pool, tenant, id, "sub-boss")
	require.NoError(t, err)
	assert.Nil(t, linked)
}

// The admin of a scope manages that scope's connections through the API, and sees no other.
func TestAScopeAdminUsesTheConnectionsAPI(t *testing.T) {
	idp := startMockIdP(t)
	pool := httpTestPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	state, _ := newTestState(t, pool, httpTestEntity())
	state.Identity = &admin.IdentityConfig{
		Shared:    pool,
		Router:    state.Router,
		Audit:     audit.NewPostgresStore(pool),
		PublicURL: "http://portal.test",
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
	alice := member("alice@acme.io")
	require.NoError(
		t,
		rolestore.AssignScopedRole(ctx, pool, tenant, alice.ID, permission.ScopedRole{
			Role:      "admin",
			ScopeType: "account",
			ScopeID:   "a1",
		}, nil),
	)
	tokenOf := func(email string) string {
		res := doRequest(t, "POST", base+"/auth/login", "", map[string]any{
			"email":    email,
			"password": "Member-Passw0rd!",
			"tenantId": tenant.String(),
		})
		require.Equal(t, 200, res.StatusCode)
		return decodeJSON(t, res)["data"].(map[string]any)["token"].(string)
	}
	ownerToken, aliceToken := tokenOf("owner@acme.io"), tokenOf("alice@acme.io")
	me := func(token string) map[string]any {
		res := doRequest(t, "GET", base+"/auth/me", token, nil)
		require.Equal(t, 200, res.StatusCode)
		return decodeJSON(t, res)["data"].(map[string]any)
	}
	assert.Equal(t, []any{}, me(ownerToken)["scopedRoles"], "an empty list, not null")
	assert.Empty(t, me(aliceToken)["roles"], "a scoped role is not a workspace role")
	assert.Equal(t, []any{map[string]any{
		"role":      "admin",
		"scopeType": "account",
		"scopeId":   "a1",
	}}, me(aliceToken)["scopedRoles"])

	// What the product leaves out grants nothing here either, and is still shown as assigned.
	state.ScopedRoles = func(
		context.Context, uuid.UUID, []permission.ScopedRole,
	) ([]permission.ScopedRole, error) {
		return nil, nil
	}
	res := doRequest(t, "GET", base+"/admin/sso/connections", aliceToken, nil)
	assert.Equal(t, 403, res.StatusCode)
	assert.Len(t, me(aliceToken)["scopedRoles"], 1)
	state.ScopedRoles = func(
		context.Context, uuid.UUID, []permission.ScopedRole,
	) ([]permission.ScopedRole, error) {
		return nil, errors.New("database away")
	}
	res = doRequest(t, "GET", base+"/auth/me", aliceToken, nil)
	assert.Equal(t, 503, res.StatusCode, "a 401 would sign them out")
	state.ScopedRoles = nil
	create := func(token string, body map[string]any) (int, map[string]any) {
		body["protocol"], body["enabled"] = "oidc", true
		body["oidc"] = map[string]any{
			"issuerUrl":    idp.srv.URL,
			"clientId":     "client-1",
			"clientSecret": "shh",
		}
		res = doRequest(t, "POST", base+"/admin/sso/connections", token, body)
		return res.StatusCode, decodeJSON(t, res)
	}

	code, wide := create(ownerToken, map[string]any{"name": "Workspace"})
	require.Equal(t, 200, code, "%v", wide)
	code, _ = create(aliceToken, map[string]any{"name": "Mine, wide"})
	assert.Equal(t, 403, code, "not a connection of the whole workspace")
	code, mine := create(aliceToken, map[string]any{
		"name":      "A1",
		"scopeType": "account",
		"scopeId":   "a1",
	})
	require.Equal(t, 200, code, "%v", mine)
	assert.Equal(t, "a1", mine["scopeId"])

	res = doRequest(t, "GET", base+"/admin/sso/connections", aliceToken, nil)
	require.Equal(t, 200, res.StatusCode)
	list := decodeJSON(t, res)["connections"].([]any)
	require.Len(t, list, 1)
	assert.Equal(t, mine["id"], list[0].(map[string]any)["id"])
	res = doRequest(t, "GET", base+"/admin/sso/connections", ownerToken, nil)
	require.Equal(t, 200, res.StatusCode)
	assert.Len(t, decodeJSON(t, res)["connections"].([]any), 2)

	res = doRequest(t, "GET", base+"/admin/sso/connections/"+wide["id"].(string), aliceToken, nil)
	assert.Equal(t, 404, res.StatusCode)
	res.Body.Close()
	res = doRequest(t, "POST", base+"/admin/sso/connections/"+mine["id"].(string)+"/domains",
		aliceToken, map[string]any{"domain": "a1.example"})
	require.Equal(t, 200, res.StatusCode)
	res.Body.Close()

	// Everything else of the workspace's administration stays closed to the scope's admin.
	res = doRequest(t, "GET", base+"/admin/sso", aliceToken, nil)
	assert.Equal(t, 403, res.StatusCode)
	res.Body.Close()
	res = doRequest(t, "GET", base+"/admin/users", aliceToken, nil)
	assert.Equal(t, 403, res.StatusCode)
	res.Body.Close()
}
