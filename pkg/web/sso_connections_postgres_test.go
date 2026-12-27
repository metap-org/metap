//go:build integration

package web_test

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/secrets"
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
