package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

type fakeHosts struct {
	tenancy.NoLifecycle
	tenants map[string]uuid.UUID
	err     error
	asked   int
}

func (f *fakeHosts) TenantForHostname(_ context.Context, host string) (uuid.UUID, bool, error) {
	f.asked++
	id, ok := f.tenants[host]
	return id, ok, f.err
}

func TestTheTenantOfARequest(t *testing.T) {
	acme, other, fallback := uuid.New(), uuid.New(), uuid.New()
	for name, c := range map[string]struct {
		host, header string
		err          error
		want         uuid.UUID
	}{
		"the host names it":          {host: "ACME.example.com:8080", want: acme},
		"the header wins":            {host: "acme.example.com", header: other.String(), want: other},
		"a header that is no id":     {host: "acme.example.com", header: "x", want: acme},
		"an unknown host":            {host: "nobody.example.com", want: fallback},
		"a lookup that did not work": {host: "acme.example.com", err: errors.New("down"), want: uuid.Nil},
	} {
		t.Run(name, func(t *testing.T) {
			state := &State{
				DefaultTenant: fallback,
				Lifecycle: &fakeHosts{
					tenants: map[string]uuid.UUID{"acme.example.com": acme},
					err:     c.err,
				},
			}
			var got uuid.UUID
			handler := requestTenant(state)(http.HandlerFunc(
				func(_ http.ResponseWriter, r *http.Request) { got = tenantctx.From(r.Context()) },
			))
			r := httptest.NewRequest(http.MethodPost, "/auth/login", nil)
			r.Host = c.host
			r.Header.Set(HeaderTenantID, c.header)
			handler.ServeHTTP(httptest.NewRecorder(), r)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestTheOriginOfAWorkspaceIsThatOfItsOwnAddress(t *testing.T) {
	acme, other := uuid.New(), uuid.New()
	for name, c := range map[string]struct {
		host, header, public string
		signedIn             uuid.UUID
		want                 string
	}{
		"its address": {
			host: "ACME.example.com:9999", public: "https://example.com", want: "https://acme.example.com",
		},
		"the port of the public URL": {
			host: "acme.example.com", public: "http://example.com:5180", want: "http://acme.example.com:5180",
		},
		"a host nobody has":      {host: "evil.example.net", public: "https://example.com"},
		"no public URL":          {host: "acme.example.com"},
		"another tenant's token": {host: "acme.example.com", public: "https://example.com", signedIn: other},
		"another tenant's id":    {host: "acme.example.com", public: "https://example.com", header: other.String()},
	} {
		t.Run(name, func(t *testing.T) {
			state := &State{
				PublicAppURL: c.public,
				Lifecycle:    &fakeHosts{tenants: map[string]uuid.UUID{"acme.example.com": acme}},
			}
			got := "not called"
			handler := requestTenant(
				state,
			)(
				http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					ctx := r.Context()
					if c.signedIn != uuid.Nil {
						ctx = tenantctx.With(ctx, c.signedIn)
					}
					got = tenantctx.Origin(ctx)
				}),
			)
			r := httptest.NewRequest(http.MethodPost, "/auth/forgot-password", nil)
			r.Host = c.host
			r.Header.Set("X-Forwarded-Host", "evil.example.net")
			r.Header.Set(HeaderTenantID, c.header)
			handler.ServeHTTP(httptest.NewRecorder(), r)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestAHostnameIsLookedUpOnceInAWhile(t *testing.T) {
	lifecycle := &fakeHosts{tenants: map[string]uuid.UUID{"acme.example.com": uuid.New()}}
	hosts := newHostTenants(lifecycle, 0)
	now := time.Now()
	hosts.known.Now = func() time.Time { return now }
	ask := func(host string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = host
		_, _, err := hosts.find(r)
		require.NoError(t, err)
	}
	ask("acme.example.com")
	ask("acme.example.com")
	ask("nobody.example.com")
	ask("nobody.example.com")
	assert.Equal(t, 2, lifecycle.asked)

	now = now.Add(hostTenantTTL)
	ask("acme.example.com")
	assert.Equal(t, 3, lifecycle.asked)

	for i := range 2 * maxHostTenants {
		ask(fmt.Sprintf("h%d.example.com", i))
	}
	assert.LessOrEqual(t, hosts.known.Len(), maxHostTenants)
}
