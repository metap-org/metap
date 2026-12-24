package tenancy

import (
	"context"
	"sync/atomic"

	"github.com/google/uuid"
)

type elsewhereKey struct{}

// WatchElsewhere returns a context, and a function that gives the last tenant that was asked for with it and is
// served elsewhere (PartialRegistry), uuid.Nil when there was none.
func WatchElsewhere(ctx context.Context) (context.Context, func() uuid.UUID) {
	seen := &atomic.Pointer[uuid.UUID]{}
	return context.WithValue(ctx, elsewhereKey{}, seen), func() uuid.UUID {
		if tenant := seen.Load(); tenant != nil {
			return *tenant
		}
		return uuid.Nil
	}
}

func noteElsewhere(ctx context.Context, tenant uuid.UUID) {
	if seen, ok := ctx.Value(elsewhereKey{}).(*atomic.Pointer[uuid.UUID]); ok {
		seen.Store(&tenant)
	}
}

// Partial is whether other processes serve some of the tenants (PartialRegistry).
func (r *Router) Partial() bool {
	if r.registry == nil {
		return false
	}
	partial, ok := r.registry.registry.(PartialRegistry)
	return ok && partial.Partial()
}
