// Wraps a TenantRegistry with a short-TTL cache so Router.Begin (called on every tenant-scoped
// request) doesn't hit the registry per request — the registry changes rarely
// (provisioning, suspend/promote), so a 30s staleness window is an acceptable tradeoff against
// DB load.
package tenancy

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/tenancy/remember"
)

const (
	registryCacheTTL = 30 * time.Second
	// registryTimeout bounds a lookup when there may be an older answer to go on with.
	registryTimeout = 2 * time.Second
)

// RegistryCache remembers "no row" (nil) too, since that lookup is exactly as expensive as a registered one
// and just as stable for the TTL window.
type RegistryCache struct {
	registry TenantRegistry
	answers  remember.Answers[*TenantRouting]
}

func NewRegistryCache(registry TenantRegistry) *RegistryCache {
	return &RegistryCache{
		registry: registry,
		answers:  remember.Answers[*TenantRouting]{TTL: registryCacheTTL},
	}
}

// KeepWhileAway goes on serving tenants that were active for this much longer when the registry cannot be
// read, so that its database is not what stops every tenant. A tenant suspended in that time stays open as
// long. Call it before the first Get. By default the lookup fails, and the request with it.
func (c *RegistryCache) KeepWhileAway(limit time.Duration) {
	c.answers.Stale = limit
	c.answers.Timeout = registryTimeout
	c.answers.Keep = func(r *TenantRouting) bool { return r != nil && r.Status == StatusActive }
}

// Get is cache-first; on a miss it looks up the registry and caches the result.
func (c *RegistryCache) Get(ctx context.Context, tenantID uuid.UUID) (*TenantRouting, error) {
	routing, err := c.answers.Get(
		ctx,
		tenantID.String(),
		func(ctx context.Context) (*TenantRouting, error) { return c.registry.Get(ctx, tenantID) },
	)
	if err != nil {
		return nil, fmt.Errorf("tenant registry lookup failed for %s: %w", tenantID, err)
	}
	return routing, nil
}
