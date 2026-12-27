// Package tenantctx carries the tenant a request belongs to through a context. A database holds one tenant and
// its tables no longer name it, so code that reads a row cannot learn the tenant from the row; the tenant is
// whatever picked the database, and the HTTP layer puts it here (from the token, the X-Tenant-ID header, or
// the deployment's default). It also puts the tenant into
// the lines of the log. Leaf package: it imports only pkg/kit, so any layer may use it.
package tenantctx

import (
	"context"
	"log/slog"
	"net"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/logs"
	"github.com/metap-org/metap/pkg/kit/standard"
)

type key struct{}

// With returns ctx carrying tenant.
func With(ctx context.Context, tenant uuid.UUID) context.Context {
	id := ""
	if tenant != uuid.Nil {
		id = tenant.String()
	}
	ctx = logs.With(ctx, slog.String(standard.LogTenantID, id))
	return context.WithValue(ctx, key{}, tenant)
}

// WithID is With for a tenant id in text, as a verified token names it. Text that is no id leaves no
// tenant in ctx rather than the one that was there: a caller must never act on a tenant it did not
// prove to belong to.
func WithID(ctx context.Context, tenant string) context.Context {
	id, err := uuid.Parse(tenant)
	if err != nil {
		id = uuid.Nil
	}
	return With(ctx, id)
}

// From is the tenant ctx carries, uuid.Nil when none was set.
func From(ctx context.Context) uuid.UUID {
	t, _ := ctx.Value(key{}).(uuid.UUID)
	return t
}

// Or is tenant when it is not uuid.Nil, else the one ctx carries.
func Or(ctx context.Context, tenant uuid.UUID) uuid.UUID {
	if tenant != uuid.Nil {
		return tenant
	}
	return From(ctx)
}

type originKey struct{}

type originOf struct {
	tenant uuid.UUID
	origin string
}

// WithOrigin returns ctx carrying the web origin (scheme://host[:port]) of tenant's own address, on which
// the request came in. The caller must have looked the host up: a Host header alone proves nothing.
func WithOrigin(ctx context.Context, tenant uuid.UUID, origin string) context.Context {
	return context.WithValue(ctx, originKey{}, originOf{tenant: tenant, origin: origin})
}

// OriginAt is the web origin at host, with the scheme and the port of publicURL (PUBLIC_APP_URL), as all addresses of a
// deployment share them. "" when publicURL has no scheme and host.
func OriginAt(publicURL, host string) string {
	public, err := url.Parse(publicURL)
	if err != nil || public.Scheme == "" || public.Host == "" || host == "" {
		return ""
	}
	if port := public.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	return strings.ToLower(public.Scheme) + "://" + host
}

// Origin is the web origin of the address the request came in on, "" when that is not an address of the
// tenant ctx carries: a request to one tenant's address that acts on another gets no origin.
func Origin(ctx context.Context) string {
	o, _ := ctx.Value(originKey{}).(originOf)
	if o.tenant == uuid.Nil || o.tenant != From(ctx) {
		return ""
	}
	return o.origin
}
