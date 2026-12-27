//go:build integration

package sso

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sign-in's state is single use and expires: a replayed or late callback is refused.
func TestSSOStateIsSingleUseAndExpires(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	now := time.Now()

	require.NoError(t, CreateSSOState(ctx, pool, uuid.Nil, "s1", "n1", "v1", now))
	got, err := ConsumeSSOState(ctx, pool, "s1", now)
	require.NoError(t, err)
	assert.Equal(t, "n1", got.Nonce)
	assert.Equal(t, "v1", got.PKCEVerifier)
	assert.Equal(t, uuid.Nil, got.Connection)

	_, err = ConsumeSSOState(ctx, pool, "s1", now)
	assert.ErrorIs(t, err, ErrSSOState, "a second use")

	conn, err := SaveConnection(ctx, pool, oidcConnection("Okta", true))
	require.NoError(t, err)
	require.NoError(t, CreateSSOState(ctx, pool, conn, "s3", "n3", "v3", now))
	got, err = ConsumeSSOState(ctx, pool, "s3", now)
	require.NoError(t, err)
	assert.Equal(t, conn, got.Connection, "the state names its connection")

	require.NoError(t, CreateSSOState(ctx, pool, uuid.Nil, "s2", "n2", "v2", now))
	_, err = ConsumeSSOState(ctx, pool, "s2", now.Add(SSOStateTTL+time.Second))
	assert.ErrorIs(t, err, ErrSSOState, "past its lifetime")

	_, err = ConsumeSSOState(ctx, pool, "unknown", now)
	assert.ErrorIs(t, err, ErrSSOState)
}

func oidcConnection(name string, enabled bool) *Connection {
	return &Connection{
		Name:     name,
		Protocol: ProviderOIDC,
		Enabled:  enabled,
		Oidc: &OidcConfig{
			IssuerURL:    "https://idp.example.com/" + name,
			ClientID:     "metap",
			EmailDomains: []string{"ignored.io"},
			Enforced:     true,
		},
	}
}

// A connection round-trips; its domains and enforcement come from the connection, not the settings.
// An enforced, enabled connection turns password sign-in off, a disabled one does not, and deleting it
// brings passwords back.
func TestConnectionsAndEnforcement(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	none, err := DefaultConnection(ctx, pool, ProviderOIDC)
	require.NoError(t, err)
	assert.Nil(t, none)

	c := oidcConnection("Okta", false)
	c.Enforced = true
	id, err := SaveConnection(ctx, pool, c)
	require.NoError(t, err)
	require.NoError(t, SyncDomains(ctx, pool, id, []string{"ACME.io"}))
	got, err := ConnectionByID(ctx, pool, id)
	require.NoError(t, err)
	assert.Equal(t, "Okta", got.Name)
	assert.Equal(t, "https://idp.example.com/Okta", got.Oidc.IssuerURL)
	assert.Equal(t, []string{"acme.io"}, got.Domains)
	assert.Equal(
		t,
		[]string{"acme.io"},
		got.Oidc.EmailDomains,
		"the settings' own list is not kept",
	)
	assert.True(t, got.Oidc.Enforced)
	enforced, err := SSOEnforcedFor(ctx, pool, "ann@acme.io")
	require.NoError(t, err)
	assert.False(t, enforced, "a disabled connection enforces nothing")

	c.ID, c.Enabled = id, true
	_, err = SaveConnection(ctx, pool, c)
	require.NoError(t, err)
	enforced, err = SSOEnforcedFor(ctx, pool, "ann@acme.io")
	require.NoError(t, err)
	assert.False(t, enforced, "a domain not proved yet enforces nothing")

	ok, err := MarkDomainVerified(ctx, pool, "acme.io", time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	enforced, err = SSOEnforcedFor(ctx, pool, "Ann@ACME.io")
	require.NoError(t, err)
	assert.True(t, enforced)
	enforced, err = SSOEnforcedFor(ctx, pool, "bob@gmail.com")
	require.NoError(t, err)
	assert.False(t, enforced, "only the connection's domains are enforced")

	c.Protocol, c.Saml, c.Oidc = ProviderSAML, &SamlConfig{}, nil
	_, err = SaveConnection(ctx, pool, c)
	assert.ErrorIs(t, err, ErrNoConnection, "a connection does not change protocol")

	require.NoError(t, DeleteConnection(ctx, pool, id))
	enforced, err = SSOEnforcedFor(ctx, pool, "ann@acme.io")
	require.NoError(t, err)
	assert.False(t, enforced)
}

// The default connection is the oldest tenant-wide one of its protocol; a scoped one never is.
func TestTheDefaultConnectionIsTheOldestTenantWideOne(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	scoped := oidcConnection("Partner", true)
	scoped.ScopeType, scoped.ScopeID = "waf.accounts", "a1"
	_, err := SaveConnection(ctx, pool, scoped)
	require.NoError(t, err)
	none, err := DefaultConnection(ctx, pool, ProviderOIDC)
	require.NoError(t, err)
	assert.Nil(t, none, "a scoped connection is never the default")

	first, err := SaveConnection(ctx, pool, oidcConnection("Okta", true))
	require.NoError(t, err)
	_, err = SaveConnection(ctx, pool, oidcConnection("Entra", true))
	require.NoError(t, err)
	def, err := DefaultConnection(ctx, pool, ProviderOIDC)
	require.NoError(t, err)
	assert.Equal(t, first, def.ID)

	all, err := ListConnections(ctx, pool)
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Equal(t, "waf.accounts", all[0].ScopeType)
	assert.Equal(t, "a1", all[0].ScopeID)
}

// An address is routed to the connection that proved its domain; each connection owns its own
// domains, a domain named again moves with its proof, and a removed connection leaves the proof.
func TestDomainRoutingNeedsAVerifiedDomain(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	now := time.Now()
	okta, err := SaveConnection(ctx, pool, oidcConnection("Okta", true))
	require.NoError(t, err)
	entra, err := SaveConnection(ctx, pool, oidcConnection("Entra", true))
	require.NoError(t, err)
	require.NoError(t, SyncDomains(ctx, pool, okta, []string{"acme.io"}))
	require.NoError(t, SyncDomains(ctx, pool, entra, []string{"beta.io"}))

	routed, err := ConnectionForDomain(ctx, pool, "ACME.io")
	require.NoError(t, err)
	assert.Nil(t, routed, "named but not verified")
	ok, err := DomainVerifiedFor(ctx, pool, okta, "bob@acme.io")
	require.NoError(t, err)
	assert.False(t, ok)

	domains, err := DomainsOf(ctx, pool, okta)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	d := domains[0]
	assert.NotEmpty(t, d.Token)
	published := func(_ context.Context, name string) ([]string, error) {
		if name == d.VerifyHost() {
			return []string{"other", " " + d.Token + " "}, nil
		}
		return nil, errors.New("no such record")
	}
	assert.True(t, DomainRecordPublished(ctx, published, d))
	assert.False(t, DomainRecordPublished(ctx, published, SSODomain{
		Domain: "evil.io",
		Token:  d.Token,
	}))

	marked, err := MarkDomainVerified(ctx, pool, "acme.io", now)
	require.NoError(t, err)
	assert.True(t, marked)
	marked, err = MarkDomainVerified(ctx, pool, "nobody.io", now)
	require.NoError(t, err)
	assert.False(t, marked, "a domain nobody named")
	routed, err = ConnectionForDomain(ctx, pool, "acme.io")
	require.NoError(t, err)
	require.NotNil(t, routed)
	assert.Equal(t, okta, routed.ID)
	ok, err = DomainVerifiedFor(ctx, pool, okta, "bob@acme.io")
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = DomainVerifiedFor(ctx, pool, entra, "bob@acme.io")
	require.NoError(t, err)
	assert.False(t, ok, "another connection cannot speak for acme.io")
	ok, err = DomainVerifiedFor(ctx, pool, okta, "bob@other.io")
	require.NoError(t, err)
	assert.False(t, ok)

	// Saving Entra does not touch Okta's domains (the settings used to drop them).
	require.NoError(t, SyncDomains(ctx, pool, entra, []string{"beta.io", "gamma.io"}))
	routed, err = ConnectionForDomain(ctx, pool, "acme.io")
	require.NoError(t, err)
	require.NotNil(t, routed)

	// A disabled connection routes nobody.
	off := oidcConnection("Okta", false)
	off.ID = okta
	_, err = SaveConnection(ctx, pool, off)
	require.NoError(t, err)
	routed, err = ConnectionForDomain(ctx, pool, "acme.io")
	require.NoError(t, err)
	assert.Nil(t, routed)

	// Entra names acme.io: it moves, proved.
	require.NoError(t, SyncDomains(ctx, pool, entra, []string{"acme.io"}))
	ok, err = DomainVerifiedFor(ctx, pool, entra, "bob@acme.io")
	require.NoError(t, err)
	assert.True(t, ok)
	left, err := DomainsOf(ctx, pool, okta)
	require.NoError(t, err)
	assert.Empty(t, left)

	// Removing Entra keeps the proof; a new connection naming acme.io needs none.
	require.NoError(t, DeleteConnection(ctx, pool, entra))
	again, err := SaveConnection(ctx, pool, oidcConnection("Okta 2", true))
	require.NoError(t, err)
	require.NoError(t, SyncDomains(ctx, pool, again, []string{"acme.io"}))
	routed, err = ConnectionForDomain(ctx, pool, "acme.io")
	require.NoError(t, err)
	require.NotNil(t, routed)
	assert.Equal(t, again, routed.ID)
}

// A SAML connection made from the settings saved before connections keeps the tenant's endpoints; a
// new one has its own.
func TestSamlConnectionEndpoints(t *testing.T) {
	tenant := uuid.New()
	id := uuid.New()
	own := (&Connection{
		ID:   id,
		Saml: &SamlConfig{},
	}).SamlURLs("https://app.acme.io/", tenant)
	assert.Equal(t, "https://app.acme.io/auth/saml/c/"+id.String()+"/acs", own.ACS)
	assert.Equal(t, own.Metadata, own.EntityID)
	kept := (&Connection{
		ID:   id,
		Saml: &SamlConfig{TenantURLs: true},
	}).SamlURLs("https://app.acme.io", tenant)
	assert.Equal(t, SamlURLsFor("https://app.acme.io", tenant), kept)
}

func TestEmailDomainsAndRoleMapping(t *testing.T) {
	open := &OidcConfig{}
	assert.True(t, open.EmailAllowed("anyone@anywhere.io"), "no list allows everyone")
	only := &OidcConfig{EmailDomains: []string{"acme.io"}}
	assert.True(t, only.EmailAllowed("bob@ACME.io"))
	assert.False(t, only.EmailAllowed("bob@acme.io.evil.com"))
	assert.False(t, only.EmailAllowed("not-an-address"))

	mapping := (&OidcConfig{
		RoleClaim: "groups",
		RoleMap: map[string]string{
			"soc":  "security_analyst",
			"devs": "developer",
		},
	}).Mapping()
	assert.ElementsMatch(t, []string{"security_analyst", "developer"}, mapping.ManagedRoles())
	assert.Equal(
		t,
		map[string]bool{"security_analyst": true},
		mapping.MappedRoles([]string{"soc", "unknown"}),
	)
}

// A domain has one owner: another connection gets it only once it is released, with its proof unless
// it must prove it afresh (a connection of a scope).
func TestADomainHasOneConnection(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	a, err := SaveConnection(ctx, pool, oidcConnection("A", true))
	require.NoError(t, err)
	b, err := SaveConnection(ctx, pool, oidcConnection("B", true))
	require.NoError(t, err)

	require.NoError(t, AddDomain(ctx, pool, a, " Acme.io ", true))
	require.NoError(t, AddDomain(ctx, pool, a, "acme.io", true), "adding it again changes nothing")
	assert.ErrorIs(t, AddDomain(ctx, pool, b, "acme.io", true), ErrDomainTaken)
	_, err = MarkDomainVerified(ctx, pool, "acme.io", time.Now())
	require.NoError(t, err)

	released, err := ReleaseDomain(ctx, pool, b, "acme.io")
	require.NoError(t, err)
	assert.False(t, released, "b does not own it")
	released, err = ReleaseDomain(ctx, pool, a, "acme.io")
	require.NoError(t, err)
	assert.True(t, released)

	require.NoError(t, AddDomain(ctx, pool, b, "acme.io", true))
	domains, err := DomainsOf(ctx, pool, b)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	assert.NotNil(t, domains[0].VerifiedAt, "the proof came with it")
	oldToken := domains[0].Token

	scoped := oidcConnection("C", true)
	scoped.ScopeType, scoped.ScopeID = "account", "a1"
	c, err := SaveConnection(ctx, pool, scoped)
	require.NoError(t, err)
	_, err = ReleaseDomain(ctx, pool, b, "acme.io")
	require.NoError(t, err)
	require.NoError(t, AddDomain(ctx, pool, c, "acme.io", false))
	domains, err = DomainsOf(ctx, pool, c)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	assert.Nil(t, domains[0].VerifiedAt, "proved afresh")
	assert.NotEqual(t, oldToken, domains[0].Token, "with a new token")
	require.NoError(t, AddDomain(ctx, pool, c, "acme.io", false), "its own: nothing changes")
	again, err := DomainsOf(ctx, pool, c)
	require.NoError(t, err)
	assert.Equal(t, domains[0].Token, again[0].Token)

	total, inScope, err := CountConnections(ctx, pool, "account", "a1")
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	assert.Equal(t, 1, inScope)
}
