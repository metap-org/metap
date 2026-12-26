package tenancy

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/metap-org/metap/pkg/secrets"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/db"
	"github.com/metap-org/metap/pkg/kit/standard"
)

type RouterErrorKind int

const (
	// ErrTenantSuspended maps to 403 — an admin suspended the tenant (e.g. non-payment).
	ErrTenantSuspended RouterErrorKind = iota
	// ErrTenantMigrating maps to 503 (retry-able) — a data-plane migration is in flight.
	ErrTenantMigrating
	// ErrTenantProvisioning maps to 503 (retry-able) — provisioning hasn't finished yet.
	ErrTenantProvisioning
	// ErrTenantExpired maps to 403 — trial expired and was never promoted to paid.
	ErrTenantExpired
	// ErrTenantDeleted maps to 404 — an admin deprovisioned the tenant; there is no resume path
	// back from this.
	ErrTenantDeleted
	// ErrInvalidSchemaName: a the registry row has a schema_name that doesn't pass the
	// whitelist in ValidateSchemaName — should never happen in practice, re-validated on every
	// read as defense-in-depth.
	ErrInvalidSchemaName
	// ErrTenantElsewhere maps to 421 — other processes serve this tenant (PartialRegistry).
	ErrTenantElsewhere
)

type RouterError struct {
	Kind RouterErrorKind
	// SchemaName is set only for ErrInvalidSchemaName.
	SchemaName string
}

func (e *RouterError) Error() string {
	switch e.Kind {
	case ErrTenantSuspended:
		return "tenant is suspended"
	case ErrTenantMigrating:
		return "tenant is mid-migration, retry shortly"
	case ErrTenantProvisioning:
		return "tenant is still provisioning, retry shortly"
	case ErrTenantExpired:
		return "tenant's trial has expired"
	case ErrTenantDeleted:
		return "tenant has been deleted"
	case ErrTenantElsewhere:
		return "tenant is served elsewhere"
	default:
		return fmt.Sprintf("invalid tenant schema name: %q", e.SchemaName)
	}
}

// ValidateSchemaName whitelists what may be interpolated into `SET LOCAL search_path TO {name}`
// — Postgres DDL-ish session settings don't accept bind parameters, so this is the only thing
// standing between a corrupted/malicious the registry row and SQL injection into every
// tenant-scoped transaction. "public" is the legacy/unregistered-tenant fallback; anything else
// must match ^t_[a-z0-9]+$.
func ValidateSchemaName(name string) error {
	if name == standard.SchemaPublic {
		return nil
	}
	suffix, ok := strings.CutPrefix(name, "t_")
	if !ok || suffix == "" {
		return &RouterError{
			Kind:       ErrInvalidSchemaName,
			SchemaName: name,
		}
	}
	for _, b := range []byte(suffix) {
		if !((b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')) {
			return &RouterError{
				Kind:       ErrInvalidSchemaName,
				SchemaName: name,
			}
		}
	}
	return nil
}

type Router struct {
	// identityWithTenant: see KeepIdentityWithTenant.
	identityWithTenant bool

	sharedPool     *pgxpool.Pool
	registry       *RegistryCache
	secretStore    secrets.Store
	dedicatedPools *poolCache
	schemaPools    *poolCache
}

func NewRouter(
	sharedPool *pgxpool.Pool,
	registry *RegistryCache,
	secretStore secrets.Store,
) *Router {
	return &Router{
		sharedPool:     sharedPool,
		registry:       registry,
		secretStore:    secretStore,
		dedicatedPools: newPoolCache(poolIdleTTL, poolCloseGrace),
		schemaPools:    newPoolCache(poolIdleTTL, poolCloseGrace),
	}
}

// NewRouterForRegistry builds a Router over any TenantRegistry: the way a tenancy service serves the
// tenant databases it provisions (its own registry, its own secret store) while the service itself may
// run on a different Router. sharedPool is the database the registry's Schema-strategy rows point at;
// a pure database-per-tenant registry never uses it.
func NewRouterForRegistry(
	sharedPool *pgxpool.Pool,
	registry TenantRegistry,
	secretStore secrets.Store,
) *Router {
	return NewRouter(sharedPool, NewRegistryCache(registry), secretStore)
}

// Secrets is the secrets.Store this router resolves tenant credentials through. Exposed so callers
// outside this package reach the *same* configured backend rather than building a second one
// from env.
func (r *Router) Secrets() secrets.Store { return r.secretStore }

// SharedPool is the shared database — where identities and members live for every tenant.
func (r *Router) SharedPool() *pgxpool.Pool { return r.sharedPool }

// dedicatedPool looks up (or opens and caches) the dedicated pool for a DedicatedDb tenant, keyed
// by dsnSecretRef rather than tenant id — keying on the thing that actually determines the
// physical connection is correct regardless of whether two tenants could share one by operator
// error.
func (r *Router) dedicatedPool(ctx context.Context, dsnSecretRef string) (*pgxpool.Pool, error) {
	pool, err := r.dedicatedPools.get(
		ctx,
		dsnSecretRef,
		func(ctx context.Context) (*pgxpool.Pool, error) {
			creds, err := r.secretStore.DbCredentials(ctx, dsnSecretRef)
			if err != nil {
				return nil, err
			}
			cfg, err := pgxpool.ParseConfig(creds.DSN)
			if err != nil {
				return nil, err
			}
			db.Trace(cfg, "tenant")
			db.LeaveDead(&cfg.ConnConfig.Config)
			return pgxpool.NewWithConfig(ctx, cfg)
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to open dedicated pool for %s: %w", dsnSecretRef, err)
	}
	return pool, nil
}

// OpenDedicatedPools lists the pools of dedicated databases that are open now: those of tenants used
// in the last minutes. Unlike PoolFor it does not keep them open.
func (r *Router) OpenDedicatedPools() []*pgxpool.Pool { return r.dedicatedPools.open() }

// HasOpenPool reports whether the database of this strategy has an open pool.
func (r *Router) HasOpenPool(strategy TenantStrategy) bool {
	return strategy.Kind == StrategyDedicatedDb && r.dedicatedPools.has(strategy.DsnSecretRef)
}

// ConnectDedicated opens one connection to a dedicated database outside its pool, for a job that looks
// at every tenant and must not leave a pool open for each. The caller closes it.
func (r *Router) ConnectDedicated(ctx context.Context, strategy TenantStrategy) (*pgx.Conn, error) {
	if strategy.Kind != StrategyDedicatedDb {
		return nil, errors.New("the tenant has no database of its own")
	}
	cfg, err := r.DedicatedConfig(ctx, strategy)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

// DedicatedConfig is how ConnectDedicated connects. It tells the server of a database without asking it.
func (r *Router) DedicatedConfig(
	ctx context.Context,
	strategy TenantStrategy,
) (*pgx.ConnConfig, error) {
	creds, err := r.secretStore.DbCredentials(ctx, strategy.DsnSecretRef)
	if err != nil {
		return nil, err
	}
	// Parsed as a pool's: the DSN may carry pool_max_conns, which a plain connection would send on.
	cfg, err := pgxpool.ParseConfig(creds.DSN)
	if err != nil {
		return nil, err
	}
	db.LeaveDead(&cfg.ConnConfig.Config)
	return cfg.ConnConfig, nil
}

// schemaPool looks up (or opens and caches) a pool whose every connection has search_path set to
// schemaName — the pool-level equivalent of what Begin does per transaction with SET LOCAL, for
// callers that genuinely can't use a transaction (DDL).
//
// "public" short-circuits to the shared pool untouched. A session-level SET search_path is
// correct here, even though Begin's own session-leak warning applies to the shared pool — the
// difference is the pool: every connection in *this* pool only ever serves this one schema.
func (r *Router) schemaPool(ctx context.Context, schemaName string) (*pgxpool.Pool, error) {
	if schemaName == standard.SchemaPublic {
		return r.sharedPool, nil
	}
	if err := ValidateSchemaName(schemaName); err != nil {
		return nil, err
	}
	pool, err := r.schemaPools.get(
		ctx,
		schemaName,
		func(ctx context.Context) (*pgxpool.Pool, error) {
			cfg := r.sharedPool.Config().Copy()
			searchPathSQL := fmt.Sprintf(`SET search_path TO %q`, schemaName)
			cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, searchPathSQL)
				return err
			}
			return pgxpool.NewWithConfig(ctx, cfg)
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to open schema pool for %s: %w", schemaName, err)
	}
	return pool, nil
}

// resolve is the shared status/strategy resolution for Begin/PoolFor — a tenant with no
// the registry row is treated as {Active, Schema("public")} — the pre-Router behavior (single
// shared public schema, isolation via the tenant_id column). This is a deliberate transitional
// compatibility shim, not the intended end state: a new caller should provision a real tenant
// rather than leaning on this fallback.
func (r *Router) resolve(ctx context.Context, tenantID uuid.UUID) (TenantStrategy, error) {
	routing, err := r.registry.Get(ctx, tenantID)
	if err == nil && routing != nil && routing.Status == StatusAsleep {
		routing, err = r.registry.wake(ctx, tenantID)
	}
	if err != nil {
		return TenantStrategy{}, err
	}
	if routing == nil {
		routing = &TenantRouting{
			Status:   StatusActive,
			Strategy: SchemaStrategy(standard.SchemaPublic),
		}
	}

	switch routing.Status {
	case StatusActive:
	case StatusSuspended:
		return TenantStrategy{}, &RouterError{Kind: ErrTenantSuspended}
	case StatusMigrating, StatusAsleep:
		return TenantStrategy{}, &RouterError{Kind: ErrTenantMigrating}
	case StatusProvisioning:
		return TenantStrategy{}, &RouterError{Kind: ErrTenantProvisioning}
	case StatusExpired:
		return TenantStrategy{}, &RouterError{Kind: ErrTenantExpired}
	case StatusDeleted:
		return TenantStrategy{}, &RouterError{Kind: ErrTenantDeleted}
	case StatusElsewhere:
		noteElsewhere(ctx, tenantID)
		return TenantStrategy{}, &RouterError{Kind: ErrTenantElsewhere}
	}
	return routing.Strategy, nil
}

// Limit is what the registry allows this tenant of name, or otherwise when it says nothing. It comes from the
// same memory as the routing, so a change applies within half a minute. A registry that cannot be read gives
// otherwise: whoever goes on to the tenant's data gets that error there.
func (r *Router) Limit(
	ctx context.Context,
	tenantID uuid.UUID,
	name string,
	otherwise int64,
) int64 {
	routing, err := r.registry.Get(ctx, tenantID)
	if err != nil || routing == nil {
		return otherwise
	}
	if limit, ok := routing.Limits[name]; ok {
		return limit
	}
	return otherwise
}

// Begin opens a transaction scoped to tenantID — every query run against the returned
// transaction sees that tenant's schema. Callers must Commit/Rollback it themselves; this never
// commits on their behalf.
func (r *Router) Begin(ctx context.Context, tenantID uuid.UUID) (pgx.Tx, error) {
	// Inside a unit of work (BeginUnit) for this tenant, "a transaction" is a savepoint on the
	// unit's: the caller commits or rolls back its part as before, and the unit decides whether it
	// all stays.
	if u := unitFrom(ctx); u != nil && u.tenant == tenantID {
		if withoutSavepoints(ctx) {
			return &joined{
				Tx:     u.tx,
				spoils: u,
			}, nil
		}
		return u.tx.Begin(ctx)
	}
	return r.begin(ctx, tenantID)
}

func (r *Router) begin(ctx context.Context, tenantID uuid.UUID) (pgx.Tx, error) {
	strategy, err := r.resolve(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return r.beginAs(ctx, strategy)
}

func (r *Router) beginAs(ctx context.Context, strategy TenantStrategy) (pgx.Tx, error) {
	switch strategy.Kind {
	case StrategySchema:
		if err := ValidateSchemaName(strategy.SchemaName); err != nil {
			return nil, err
		}
		tx, err := r.sharedPool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		// SET LOCAL = transaction-scoped, cleans up on commit/rollback automatically — must
		// never be session-level SET, which would leak this tenant's schema to whichever
		// request the pool hands this physical connection to next.
		if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+strategy.SchemaName); err != nil {
			tx.Rollback(ctx)
			return nil, err
		}
		return tx, nil
	default:
		pool, err := r.dedicatedPool(ctx, strategy.DsnSecretRef)
		if err != nil {
			return nil, err
		}
		return pool.Begin(ctx)
	}
}

// PoolFor resolves tenantID's actual pool — the pool-level counterpart to Begin, for a caller
// that needs to run non-transactional statements (e.g. CREATE INDEX CONCURRENTLY, which can't
// run inside Begin's transaction) against the right tenant's data.
//
// Schema strategy goes through schemaPool, so the returned pool's search_path actually points at
// that tenant's schema — not the shared pool unconditionally the way an earlier version of this
// method did (a real bug: a t_<uuid> tenant was served the shared pool, whose default
// search_path resolves public, metadata, control, so a caller going through PoolFor read/wrote a
// different physical schema than Begin did for the same tenant).
func (r *Router) PoolFor(ctx context.Context, tenantID uuid.UUID) (*pgxpool.Pool, error) {
	strategy, err := r.resolve(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return r.poolOf(ctx, strategy)
}

func (r *Router) poolOf(ctx context.Context, strategy TenantStrategy) (*pgxpool.Pool, error) {
	switch strategy.Kind {
	case StrategySchema:
		return r.schemaPool(ctx, strategy.SchemaName)
	default:
		return r.dedicatedPool(ctx, strategy.DsnSecretRef)
	}
}

// Reachable reports why the data of a tenant cannot be used right now, though it may be soon: it is on its way
// to another place or there already, or its own database does not answer. nil also for a tenant that is not served at all, as
// waiting does not help it, and for one in the shared database.
func (r *Router) Reachable(ctx context.Context, tenantID uuid.UUID) error {
	strategy, err := r.resolve(ctx, tenantID)
	if err != nil {
		if refused, ok := errors.AsType[*RouterError](
			err,
		); ok &&
			(refused.Kind == ErrTenantMigrating || refused.Kind == ErrTenantElsewhere) {
			return err
		}
		return nil
	}
	if strategy.Kind != StrategyDedicatedDb {
		return nil
	}
	pool, err := r.dedicatedPool(ctx, strategy.DsnSecretRef)
	if err != nil {
		return err
	}
	return pool.Ping(ctx)
}

// singleDatabase is the registry of a deployment that has one database and no tenants (roadmap 128):
// it has a row for nobody, so every tenant id resolves to the fallback below, the one database.
type singleDatabase struct{}

func (singleDatabase) Get(context.Context, uuid.UUID) (*TenantRouting, error) { return nil, nil }

// NewSingleDatabaseRouter is a Router that never reads the registry: whatever tenant id a caller
// passes, its data is in sharedPool's database. Use it for a product that has no tenants of its own.
// A product that does (one database each) brings its own registry through NewRouter.
func NewSingleDatabaseRouter(sharedPool *pgxpool.Pool, secretStore secrets.Store) *Router {
	return NewRouter(sharedPool, NewRegistryCache(singleDatabase{}), secretStore)
}
