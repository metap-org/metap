// Package tenancy is the multi-tenancy seam: the TenantRegistry a tenancy service plugs in, Router
// (opens every tenant-scoped transaction), SecretStore (pluggable tenant-credential resolution),
// tenant provisioning, per-tenant schema isolation, and the PolicyStore/RequestContext glue that
// needs Router to reach a tenant's own database. No HTTP, no business-entity knowledge — a plain
// library, same shape as permission.
package tenancy

// TenantStatus mirrors the registry.status.
type TenantStatus int

const (
	StatusProvisioning TenantStatus = iota
	StatusActive
	StatusMigrating
	StatusSuspended
	StatusExpired
	// StatusDeleted is terminal, never reversible. Deliberately does not drop the tenant's physical
	// data. Only ever changes what Router.Begin does: refuse permanently.
	StatusDeleted
	// StatusElsewhere is a tenant that other processes serve (PartialRegistry). No registry stores it.
	StatusElsewhere
	// StatusAsleep is a tenant whose database is away until somebody needs it (TenantWaker).
	StatusAsleep
)

func (s TenantStatus) String() string {
	switch s {
	case StatusProvisioning:
		return "provisioning"
	case StatusActive:
		return "active"
	case StatusMigrating:
		return "migrating"
	case StatusSuspended:
		return "suspended"
	case StatusExpired:
		return "expired"
	case StatusAsleep:
		return "asleep"
	case StatusElsewhere:
		return "elsewhere"
	default:
		return "deleted"
	}
}

func ParseTenantStatus(s string) (TenantStatus, error) {
	switch s {
	case "provisioning":
		return StatusProvisioning, nil
	case "active":
		return StatusActive, nil
	case "migrating":
		return StatusMigrating, nil
	case "suspended":
		return StatusSuspended, nil
	case "expired":
		return StatusExpired, nil
	case "deleted":
		return StatusDeleted, nil
	default:
		return 0, unknownStatusError(s)
	}
}

type unknownStatusError string

func (e unknownStatusError) Error() string {
	return "unknown the registry.status value: " + string(e)
}

// TenantStrategyKind discriminates TenantStrategy's two shapes.
type TenantStrategyKind int

const (
	StrategySchema TenantStrategyKind = iota
	StrategyDedicatedDb
)

// TenantStrategy mirrors the registry.strategy plus whichever of schema_name/dsn_secret_ref
// that strategy uses.
type TenantStrategy struct {
	Kind         TenantStrategyKind
	SchemaName   string // set when Kind == StrategySchema
	DsnSecretRef string // set when Kind == StrategyDedicatedDb
}

func SchemaStrategy(schemaName string) TenantStrategy {
	return TenantStrategy{
		Kind:       StrategySchema,
		SchemaName: schemaName,
	}
}

func DedicatedDbStrategy(dsnSecretRef string) TenantStrategy {
	return TenantStrategy{
		Kind:         StrategyDedicatedDb,
		DsnSecretRef: dsnSecretRef,
	}
}

type TenantRouting struct {
	Status   TenantStatus
	Strategy TenantStrategy
	// Limits are what this tenant may use when that is not what the service gives everybody, by name
	// (Router.Limit). A name without an entry has the service's own limit. A registry sets them here, or has
	// them apart as TenantLimits.
	Limits map[string]int64
}

// LimitRequestsPerSecond is the limit that metap itself reads: signed-in requests of the whole tenant to one
// process, 0 for as many as it sends. Other names belong to the product.
const LimitRequestsPerSecond = "requestsPerSecond"
