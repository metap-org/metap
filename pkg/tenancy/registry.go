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
