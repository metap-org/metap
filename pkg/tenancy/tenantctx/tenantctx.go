// Package tenantctx carries the tenant a request belongs to through a context. A database holds one tenant and
// its tables no longer name it, so code that reads a row cannot learn the tenant from the row; the tenant is
// whatever picked the database, and the HTTP layer puts it here (from the token, the X-Tenant-ID header, or
// the deployment's default). Leaf package: it imports nothing else of metap, so any layer may use it.
package tenantctx

import (
	"context"

	"github.com/google/uuid"
)

type key struct{}

// With returns ctx carrying tenant.
func With(ctx context.Context, tenant uuid.UUID) context.Context {
	return context.WithValue(ctx, key{}, tenant)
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
