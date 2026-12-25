package web

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/remember"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// HeaderTenantID is the header a front proxy sets after resolving the tenant from the host.
const HeaderTenantID = "X-Tenant-ID"

// requestTenant puts the tenant a request belongs to in its context: the X-Tenant-ID header when it is a valid
// id, else the one the Host names (State.Lifecycle), else the deployment's default. Rows no longer name their
// tenant (a database holds one), so code that builds a token or a request context from a row reads it from here
// (tenantctx.From). A signed-in request's own tenant is its token's claim, resolved separately by authenticate:
// neither the header nor the Host grants anything, they say which tenant a sign-in is tried against.
//
// A Host that names a tenant, when it is what decides, also gives the origin of that tenant's address (tenantctx.Origin), for links in
// mails and for security keys.
func requestTenant(state *State) func(http.Handler) http.Handler {
	hosts := newHostTenants(state.Lifecycle, state.TenantsWhileAway)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, tenant := r.Context(), state.DefaultTenant
			if id, err := uuid.Parse(r.Header.Get(HeaderTenantID)); err == nil {
				tenant = id
			} else if id, found, err := hosts.find(r); err != nil {
				// Not the default: the request may belong to a tenant that could not be looked up.
				slog.ErrorContext(
					r.Context(),
					"looking up the tenant of a hostname",
					standard.LogError,
					err,
				)
				tenant = uuid.Nil
			} else if found {
				tenant = id
				ctx = tenantctx.WithOrigin(ctx, id, originAt(state.PublicAppURL, r))
			}
			next.ServeHTTP(w, r.WithContext(tenantctx.With(ctx, tenant)))
		})
	}
}

// originAt is the origin of the address r came in on. Scheme and port are those of the public app URL, as
// this service may sit behind a proxy; "" without one.
func originAt(publicAppURL string, r *http.Request) string {
	public, err := url.Parse(publicAppURL)
	host, ok := requestHostname(r)
	if err != nil || public.Scheme == "" || public.Host == "" || !ok {
		return ""
	}
	if port := public.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	return strings.ToLower(public.Scheme) + "://" + host
}

const (
	hostTenantTTL     = 30 * time.Second
	hostTenantTimeout = 3 * time.Second
	// maxHostTenants bounds the memory a caller sending made-up Host headers can take.
	maxHostTenants = 4096
)

// hostTenants remembers which tenant a hostname names, and that it names none, for hostTenantTTL: the
// question comes with every request and may go to another service. With stale it goes on with the last known
// tenant for that much longer while the question cannot be answered.
type hostTenants struct {
	lifecycle tenancy.WorkspaceLifecycle
	known     remember.Answers[hostTenant]
}

type hostTenant struct {
	id    uuid.UUID
	found bool
}

func newHostTenants(lifecycle tenancy.WorkspaceLifecycle, stale time.Duration) *hostTenants {
	return &hostTenants{
		lifecycle: lifecycle,
		known: remember.Answers[hostTenant]{
			TTL:     hostTenantTTL,
			Stale:   stale,
			Keep:    func(h hostTenant) bool { return h.found },
			Timeout: hostTenantTimeout,
			Max:     maxHostTenants,
		},
	}
}

func (h *hostTenants) find(r *http.Request) (uuid.UUID, bool, error) {
	if h.lifecycle == nil {
		return uuid.Nil, false, nil
	}
	host, ok := requestHostname(r)
	if !ok {
		return uuid.Nil, false, nil
	}
	got, err := h.known.Get(r.Context(), host, func(ctx context.Context) (hostTenant, error) {
		id, found, err := h.lifecycle.TenantForHostname(ctx, host)
		return hostTenant{
			id:    id,
			found: found,
		}, err
	})
	return got.id, got.found, err
}
