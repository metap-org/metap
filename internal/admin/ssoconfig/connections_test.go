package ssoconfig

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/sso"
)

func oidcConnection(name string) *SaveSsoConnectionRequest {
	return &SaveSsoConnectionRequest{
		Name:     name,
		Protocol: sso.ProviderOIDC,
		Enabled:  true,
		Oidc: &SaveSsoConnectionOidc{
			IssuerUrl:    "https://idp.acme.io",
			ClientId:     "c1",
			ClientSecret: "s3cret",
		},
	}
}

func TestEachConnectionKeepsItsOwnSecret(t *testing.T) {
	w := newWorld("https://app.acme.io")
	ctx := w.as(w.owner, "admin")
	a, err := w.svc.CreateConnection(ctx, oidcConnection("Acme"))
	require.NoError(t, err)
	b, err := w.svc.CreateConnection(ctx, oidcConnection("Globex"))
	require.NoError(t, err)
	assert.NotEqual(t, a.Id, b.Id)
	assert.True(t, a.Oidc.HasClientSecret)
	assert.Equal(t, "https://app.acme.io/auth/sso/callback", a.Oidc.RedirectUri)
	assert.Len(t, w.vault, 2, "one secret per connection")

	// Saving with no secret keeps the stored one; the audit trail never holds it.
	upd := oidcConnection("Acme Corp")
	upd.Oidc.ClientSecret = ""
	got, err := w.svc.UpdateConnection(ctx, a.Id, upd)
	require.NoError(t, err)
	assert.Equal(t, "Acme Corp", got.Name)
	assert.True(t, got.Oidc.HasClientSecret)
	for _, e := range w.audit.entries {
		for _, d := range e.Diff {
			assert.NotContains(t, string(d), "s3cret")
		}
	}

	_, err = w.svc.DeleteConnection(ctx, &ConnectionIDRequest{Id: a.Id})
	require.NoError(t, err)
	assert.Len(t, w.vault, 1, "the deleted connection's secret goes with it")
	list, err := w.svc.ListConnections(ctx, &kernel.Empty{})
	require.NoError(t, err)
	require.Len(t, list.Connections, 1)
	assert.Equal(t, b.Id, list.Connections[0].Id)
}

func TestConnectionRefusals(t *testing.T) {
	w := newWorld("https://app.acme.io")
	ctx := w.as(w.owner, "admin")

	r := oidcConnection("")
	_, err := w.svc.CreateConnection(ctx, r)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "a name is required")

	r = oidcConnection("Acme")
	r.Saml = &SaveSsoConnectionSaml{}
	_, err = w.svc.CreateConnection(ctx, r)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "one protocol's settings")

	r = oidcConnection("Acme")
	r.Oidc.ClientSecret = ""
	_, err = w.svc.CreateConnection(ctx, r)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "a secret is required at creation")

	r = oidcConnection("Acme")
	r.Enforced = true
	_, err = w.svc.CreateConnection(w.as(uuid.New(), "admin"), r)
	assert.Equal(t, http.StatusForbidden, statusOf(err), "only the owner enforces")

	_, err = w.svc.CreateConnection(w.as(w.owner, "viewer"), oidcConnection("Acme"))
	assert.Equal(t, http.StatusForbidden, statusOf(err))

	c, err := w.svc.CreateConnection(ctx, oidcConnection("Acme"))
	require.NoError(t, err)
	saml := &SaveSsoConnectionRequest{
		Name:     "Acme",
		Protocol: sso.ProviderSAML,
		Saml:     &SaveSsoConnectionSaml{IdpMetadataXml: "<x/>"},
	}
	_, err = w.svc.UpdateConnection(ctx, c.Id, saml)
	assert.Equal(t, http.StatusBadRequest, statusOf(err), "the protocol is fixed")

	_, err = w.svc.GetConnection(ctx, &ConnectionIDRequest{Id: "nope"})
	assert.Equal(t, http.StatusNotFound, statusOf(err))
	_, err = w.svc.GetConnection(ctx, &ConnectionIDRequest{Id: uuid.NewString()})
	assert.Equal(t, http.StatusNotFound, statusOf(err))
	assert.Len(t, w.vault, 1, "nothing stored for a refused connection")
}

func TestAnAdminMayTurnEnforcementOffButNotOn(t *testing.T) {
	w := newWorld("https://app.acme.io")
	r := oidcConnection("Acme")
	r.Enforced = true
	c, err := w.svc.CreateConnection(w.as(w.owner, "admin"), r)
	require.NoError(t, err)

	admin := w.as(uuid.New(), "admin")
	keep := oidcConnection("Acme renamed")
	keep.Enforced = true
	keep.Oidc.ClientSecret = ""
	_, err = w.svc.UpdateConnection(admin, c.Id, keep)
	require.NoError(t, err, "editing an enforced connection does not need the owner")

	off := oidcConnection("Acme")
	off.Oidc.ClientSecret = ""
	got, err := w.svc.UpdateConnection(admin, c.Id, off)
	require.NoError(t, err)
	assert.False(t, got.Enforced)

	_, err = w.svc.UpdateConnection(admin, c.Id, keep)
	assert.Equal(t, http.StatusForbidden, statusOf(err), "turning it back on is the owner's")
}

func TestTheConnectionLimit(t *testing.T) {
	w := newWorld("https://app.acme.io")
	for i := 0; i < sso.MaxConnections; i++ {
		w.store.conns = append(w.store.conns, sso.Connection{ID: uuid.New()})
	}
	_, err := w.svc.CreateConnection(w.as(w.owner, "admin"), oidcConnection("One more"))
	assert.Equal(t, http.StatusConflict, statusOf(err))
}

func TestConnectionDomains(t *testing.T) {
	w := newWorld("https://app.acme.io")
	ctx := w.as(w.owner, "admin")
	a, err := w.svc.CreateConnection(ctx, oidcConnection("Acme"))
	require.NoError(t, err)
	b, err := w.svc.CreateConnection(ctx, oidcConnection("Globex"))
	require.NoError(t, err)

	got, err := w.svc.AddConnectionDomain(ctx, a.Id, &AddSsoDomainRequest{Domain: " ACME.io "})
	require.NoError(t, err)
	require.Len(t, got.Domains, 1)
	assert.Equal(t, "acme.io", got.Domains[0].Domain)
	assert.Equal(t, "pending", got.Domains[0].Status)

	_, err = w.svc.AddConnectionDomain(ctx, b.Id, &AddSsoDomainRequest{Domain: "acme.io"})
	assert.Equal(t, http.StatusConflict, statusOf(err), "one owner per domain")
	_, err = w.svc.AddConnectionDomain(ctx, a.Id, &AddSsoDomainRequest{Domain: "not a domain"})
	assert.Equal(t, http.StatusBadRequest, statusOf(err))

	verify := &ConnectionDomainRequest{
		Id:     a.Id,
		Domain: "acme.io",
	}
	_, err = w.svc.VerifyConnectionDomain(ctx, verify)
	assert.Equal(t, http.StatusConflict, statusOf(err), "the record is not there yet")
	w.store.checkResult = true
	got, err = w.svc.VerifyConnectionDomain(ctx, verify)
	require.NoError(t, err)
	assert.Equal(t, "verified", got.Domains[0].Status)

	_, err = w.svc.VerifyConnectionDomain(ctx, &ConnectionDomainRequest{
		Id:     b.Id,
		Domain: "acme.io",
	})
	assert.Equal(t, http.StatusNotFound, statusOf(err), "only the owner's domains are verified")

	_, err = w.svc.RemoveConnectionDomain(ctx, verify)
	require.NoError(t, err)
	_, err = w.svc.RemoveConnectionDomain(ctx, verify)
	assert.Equal(t, http.StatusNotFound, statusOf(err))
	got, err = w.svc.AddConnectionDomain(ctx, b.Id, &AddSsoDomainRequest{Domain: "acme.io"})
	require.NoError(t, err, "a released domain may go to another connection")
	assert.Equal(t, "verified", got.Domains[0].Status, "with its proof")
}

func TestTestConnection(t *testing.T) {
	w := newWorld("https://app.acme.io")
	ctx := w.as(w.owner, "admin")
	c, err := w.svc.CreateConnection(ctx, oidcConnection("Acme"))
	require.NoError(t, err)
	res, err := w.svc.TestConnection(ctx, &ConnectionIDRequest{Id: c.Id})
	require.NoError(t, err)
	assert.True(t, res.Ok)
	w.provider.reachable = false
	res, err = w.svc.TestConnection(ctx, &ConnectionIDRequest{Id: c.Id})
	require.NoError(t, err)
	assert.False(t, res.Ok)
	assert.NotEmpty(t, res.Problem)
}
