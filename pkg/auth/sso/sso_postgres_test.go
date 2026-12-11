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

	require.NoError(t, CreateSSOState(ctx, pool, uuid.New(), "s1", "n1", "v1", now))
	got, err := ConsumeSSOState(ctx, pool, "s1", now)
	require.NoError(t, err)
	assert.Equal(t, "n1", got.Nonce)
	assert.Equal(t, "v1", got.PKCEVerifier)

	_, err = ConsumeSSOState(ctx, pool, "s1", now)
	assert.ErrorIs(t, err, ErrSSOState, "a second use")

	require.NoError(t, CreateSSOState(ctx, pool, uuid.New(), "s2", "n2", "v2", now))
	_, err = ConsumeSSOState(ctx, pool, "s2", now.Add(SSOStateTTL+time.Second))
	assert.ErrorIs(t, err, ErrSSOState, "past its lifetime")

	_, err = ConsumeSSOState(ctx, pool, "unknown", now)
	assert.ErrorIs(t, err, ErrSSOState)
}

// The OIDC settings round-trip; an enforced, enabled config turns password sign-in off, a disabled
// one does not, and deleting it brings passwords back.
func TestOidcConfigAndEnforcement(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant := uuid.New()

	cfg, enabled, err := StoredOidcConfig(ctx, pool, tenant)
	require.NoError(t, err)
	assert.Nil(t, cfg)
	assert.False(t, enabled)
	provider, err := ProviderOf(ctx, pool, tenant)
	require.NoError(t, err)
	assert.Empty(t, provider)

	want := &OidcConfig{
		IssuerURL:    "https://idp.example.com",
		ClientID:     "metap",
		EmailDomains: []string{"acme.io"},
		Enforced:     true,
	}
	require.NoError(t, SaveOidcConfig(ctx, pool, tenant, want, false))
	cfg, enabled, err = StoredOidcConfig(ctx, pool, tenant)
	require.NoError(t, err)
	assert.False(t, enabled)
	assert.Equal(t, want.IssuerURL, cfg.IssuerURL)
	enforced, err := SSOEnforced(ctx, pool, tenant)
	require.NoError(t, err)
	assert.False(t, enforced, "a disabled config enforces nothing")

	require.NoError(t, SaveOidcConfig(ctx, pool, tenant, want, true))
	enforced, err = SSOEnforced(ctx, pool, tenant)
	require.NoError(t, err)
	assert.True(t, enforced)
	provider, err = ProviderOf(ctx, pool, tenant)
	require.NoError(t, err)
	assert.Equal(t, "oidc", provider)

	require.NoError(t, DeleteOidcConfig(ctx, pool, tenant))
	enforced, err = SSOEnforced(ctx, pool, tenant)
	require.NoError(t, err)
	assert.False(t, enforced)
}

// A tenant is routed to by email domain only once it has proved it owns the domain.
func TestDomainRoutingNeedsAVerifiedDomain(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant := uuid.New()
	now := time.Now()
	require.NoError(t, SaveOidcConfig(ctx, pool, tenant, &OidcConfig{
		IssuerURL:    "https://idp.example.com",
		ClientID:     "metap",
		EmailDomains: []string{"acme.io"},
	}, true))
	require.NoError(t, SyncDomains(ctx, pool, tenant, []string{"acme.io"}))

	routed, err := TenantsForEmailDomain(ctx, pool, "ACME.io")
	require.NoError(t, err)
	assert.Empty(t, routed, "named but not verified")
	ok, err := DomainVerifiedFor(ctx, pool, tenant, "bob@acme.io")
	require.NoError(t, err)
	assert.False(t, ok)

	domains, err := Domains(ctx, pool, tenant)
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

	marked, err := MarkDomainVerified(ctx, pool, tenant, "acme.io", now)
	require.NoError(t, err)
	assert.True(t, marked)
	routed, err = TenantsForEmailDomain(ctx, pool, "acme.io")
	require.NoError(t, err)
	assert.Len(t, routed, 1)
	ok, err = DomainVerifiedFor(ctx, pool, tenant, "bob@acme.io")
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = DomainVerifiedFor(ctx, pool, tenant, "bob@other.io")
	require.NoError(t, err)
	assert.False(t, ok)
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
