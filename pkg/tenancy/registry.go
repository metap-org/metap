// TenantRegistry is an interface, not a concrete type, for the same reason PolicyStore is —
// swapping storage without touching Router/RegistryCache.
package tenancy

import (
	"context"
	"time"

	"github.com/google/uuid"
)

type TenantRegistry interface {
	Get(ctx context.Context, tenantID uuid.UUID) (*TenantRouting, error)
}

// TenantLimits is what a registry may also offer: TenantRouting.Limits, asked for after Get for an active tenant
// whose routing has none. When they cannot be read the tenant is served all the same, with the service's own limits.
type TenantLimits interface {
	Limits(ctx context.Context, tenantID uuid.UUID) (map[string]int64, error)
}

// PartialRegistry is what a registry may also offer when the tenants are divided among groups of processes, each
// with its own queue and databases. Its List gives only the tenants of this process, and its Get fails for the
// others with an error that has the method TenantElsewhere() bool. A request for such a tenant is answered with 421
// and the header X-Tenant-Elsewhere, so that a proxy in front can send it to the right group.
type PartialRegistry interface {
	TenantRegistry
	// Partial is whether it leaves out any tenant.
	Partial() bool
}

// TenantWaker is what a registry may also offer when it answers StatusAsleep: Wake returns when the database of the tenant
// is there again, also when somebody else woke it. The request that needed the database waits for it, up to wakeLimit. A List
// should leave out tenants that are asleep, or the work in the background wakes them.
type TenantWaker interface {
	Wake(ctx context.Context, tenantID uuid.UUID) error
}

// TenantLister is what a registry may also offer: every tenant it knows. A caller that has to visit
// each tenant's database (draining audit entries, bootstrapping accounts) uses it when the registry
// has it, and otherwise knows only the shared database.
type TenantLister interface {
	List(ctx context.Context) ([]TenantSummary, error)
}

// TenantSummary is one tenant a registry lists — unlike TenantRouting (which Router
// needs and nothing else), this carries the columns an operator actually wants to see.
type TenantSummary struct {
	ID             uuid.UUID
	Tier           string
	Strategy       TenantStrategy
	Status         TenantStatus
	CreatedAt      time.Time
	TrialExpiresAt *time.Time
	Product        *string
}
