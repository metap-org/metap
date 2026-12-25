// Wraps a TenantRegistry with a short-TTL cache so Router.Begin (called on every tenant-scoped
// request) doesn't hit the registry per request — the registry changes rarely
// (provisioning, suspend/promote), so a 30s staleness window is an acceptable tradeoff against
// DB load.
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/tenancy/remember"
)

const (
	registryCacheTTL = 30 * time.Second
	// registryTimeout bounds a lookup when there may be an older answer to go on with.
	registryTimeout = 2 * time.Second
	// wakeLimit is how long a request waits for a tenant that is asleep.
	wakeLimit = 20 * time.Second
)

// RegistryCache remembers "no row" (nil) too, since that lookup is exactly as expensive as a registered one
// and just as stable for the TTL window.
type RegistryCache struct {
	registry TenantRegistry
	answers  remember.Answers[*TenantRouting]
	waking   singleflight.Group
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

func (c *RegistryCache) lookUp(ctx context.Context, tenantID uuid.UUID) (*TenantRouting, error) {
	routing, err := c.registry.Get(ctx, tenantID)
	var refused interface{ TenantElsewhere() bool }
	if errors.As(err, &refused) && refused.TenantElsewhere() {
		// An answer and no failure: after a failure the last answer would go on for a while.
		return &TenantRouting{Status: StatusElsewhere}, nil
	}
	// Anybody can name a tenant that does not exist, and nobody is served in one that is not active.
	if err != nil || routing == nil || routing.Status != StatusActive {
		return routing, err
	}
	source, ok := c.registry.(TenantLimits)
	if !ok || routing.Limits != nil {
		return routing, nil
	}
	limits, err := source.Limits(ctx, tenantID)
	if err != nil {
		slog.WarnContext(ctx, "cannot read the limits of a tenant, it has those of the service",
			standard.LogTenantID, tenantID, standard.LogError, err)
		return routing, nil
	}
	limited := *routing
	limited.Limits = limits
	return &limited, nil
}

// Get is cache-first; on a miss it looks up the registry and caches the result.
func (c *RegistryCache) Get(ctx context.Context, tenantID uuid.UUID) (*TenantRouting, error) {
	routing, err := c.answers.Get(
		ctx,
		tenantID.String(),
		func(ctx context.Context) (*TenantRouting, error) { return c.lookUp(ctx, tenantID) },
	)
	if err != nil {
		return nil, fmt.Errorf("tenant registry lookup failed for %s: %w", tenantID, err)
	}
	return routing, nil
}

// wake waits until the database of a tenant that was asleep is there, and returns its routing. It is still
// StatusAsleep when that did not work, which is an answer that the caller may ask for again.
func (c *RegistryCache) wake(ctx context.Context, tenantID uuid.UUID) (*TenantRouting, error) {
	asleep := &TenantRouting{Status: StatusAsleep}
	waker, ok := c.registry.(TenantWaker)
	if !ok {
		return asleep, nil
	}
	key := tenantID.String()
	// The first one who leaves does not stop it for the others.
	woken := c.waking.DoChan(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wakeLimit)
		defer cancel()
		err := waker.Wake(ctx, tenantID)
		if err == nil {
			c.answers.Forget(key)
		}
		return nil, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-woken:
		if result.Err != nil {
			slog.ErrorContext(
				ctx,
				"a tenant does not wake up",
				standard.LogTenantID,
				tenantID,
				standard.LogError,
				result.Err,
			)
			return asleep, nil
		}
	}
	return c.Get(ctx, tenantID)
}
