//go:build integration

package sso

import (
	"context"
	"io/fs"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/migrations"
)

// The settings saved before connections become one connection per protocol with the same id: the
// domains go to the connection whose settings named them, a domain both named to OpenID Connect, and the
// subjects already signed in keep signing in as the same member.
func TestMigration0110CarriesTheSettingsOver(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	script := func(name string) {
		raw, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, string(raw))
		require.NoError(t, err, name)
	}
	script("0110_sso_connections.down.sql")

	oidc, saml := uuid.New(), uuid.New()
	_, err := pool.Exec(
		ctx,
		`INSERT INTO meta_tenant_auth_configs (id, provider_kind, enabled, config)
		VALUES ($1, 'oidc', true, '{"issuerUrl":"https://idp.acme.io","clientId":"c1",
			"clientSecretRef":"ref","emailDomains":["acme.io","both.io"],"enforced":true}'),
		($2, 'saml', false, '{"idpMetadataXml":"<x/>","emailDomains":["beta.io","both.io"]}')`,
		oidc,
		saml,
	)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO meta_sso_domains (domain, token, verified_at)
		VALUES ('acme.io', 't1', now()), ('beta.io', 't2', NULL), ('both.io', 't3', now()),
		('orphan.io', 't4', now())`)
	require.NoError(t, err)
	member, other := uuid.New(), uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO meta_users (id, email, display_name, status, auth_provider,
		external_subject) VALUES ($1, 'bob@acme.io', 'Bob', 'active', 'oidc', 'sub-bob'),
		($2, 'ann@beta.io', 'Ann', 'active', 'saml', 'ann@beta.io')`, member, other)
	require.NoError(t, err)

	script("0110_sso_connections.sql")

	o, err := ConnectionByID(ctx, pool, oidc)
	require.NoError(t, err)
	require.NotNil(t, o)
	assert.Equal(t, ProviderOIDC, o.Protocol)
	assert.True(t, o.Enabled)
	assert.True(t, o.Enforced)
	assert.Equal(t, "https://idp.acme.io", o.Oidc.IssuerURL)
	assert.Equal(t, "ref", o.Oidc.ClientSecretRef, "the secret stays where it was")
	assert.ElementsMatch(t, []string{"acme.io", "both.io"}, o.Domains)
	s, err := ConnectionByID(ctx, pool, saml)
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.False(t, s.Enabled)
	assert.False(t, s.Enforced)
	assert.True(t, s.Saml.TenantURLs, "its provider is registered with the tenant's endpoints")
	assert.Equal(t, []string{"beta.io"}, s.Domains)

	routed, err := ConnectionForDomain(ctx, pool, "both.io")
	require.NoError(t, err)
	require.NotNil(t, routed)
	assert.Equal(t, oidc, routed.ID)
	routed, err = ConnectionForDomain(ctx, pool, "orphan.io")
	require.NoError(t, err)
	assert.Nil(t, routed, "a domain no settings named routes nowhere")

	var linked uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT user_id FROM meta_user_identities
		WHERE connection_id = $1 AND subject = 'sub-bob'`, oidc).Scan(&linked))
	assert.Equal(t, member, linked)
	require.NoError(t, pool.QueryRow(ctx, `SELECT user_id FROM meta_user_identities
		WHERE connection_id = $1 AND subject = 'ann@beta.io'`, saml).Scan(&linked))
	assert.Equal(t, other, linked)
}
