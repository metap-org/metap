package tenancy

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// KeepIdentityWithTenant makes accounts, sessions, keys and the audit trail of a tenant live in the
// tenant's own database instead of the service's. It is for services whose tenants are made by a
// tenancy service, which puts a workspace's first account in the workspace's database. Call it
// before the router is used.
func (r *Router) KeepIdentityWithTenant() { r.identityWithTenant = true }

// IdentityPool is the pool that holds the accounts and the audit trail of tenant: the shared one,
// or the tenant's own after KeepIdentityWithTenant. A tenant that may not be served (suspended,
// deleted) is then an error, never the shared pool.
func (r *Router) IdentityPool(ctx context.Context, tenant uuid.UUID) (*pgxpool.Pool, error) {
	if !r.identityWithTenant || tenant == uuid.Nil {
		return r.sharedPool, nil
	}
	return r.PoolFor(ctx, tenant)
}

// IdentityPoolToReopen is IdentityPool for what reopens a tenant, such as the emailed link that cancels its
// deletion: it also gives the pool of a suspended tenant. Nothing else may use it, as a suspended tenant is not
// served.
func (r *Router) IdentityPoolToReopen(
	ctx context.Context,
	tenant uuid.UUID,
) (*pgxpool.Pool, error) {
	pool, err := r.IdentityPool(ctx, tenant)
	if refused, ok := errors.AsType[*RouterError](err); !ok || refused.Kind != ErrTenantSuspended {
		return pool, err
	}
	routing, err := r.registry.Get(ctx, tenant)
	if err != nil {
		return nil, err
	}
	if routing == nil || routing.Status != StatusSuspended && routing.Status != StatusActive {
		return nil, &RouterError{Kind: ErrTenantDeleted}
	}
	return r.poolOf(ctx, routing.Strategy)
}

// IdentityDB runs statements on the IdentityPool of the tenant in the context (tenantctx).
type IdentityDB struct{ router *Router }

// IdentityDB returns the identity database of this router's tenants.
func (r *Router) IdentityDB() IdentityDB { return IdentityDB{router: r} }

// Pool is the pool behind the tenant in ctx.
func (d IdentityDB) Pool(ctx context.Context) (*pgxpool.Pool, error) {
	return d.router.IdentityPool(ctx, tenantctx.From(ctx))
}

func (d IdentityDB) Begin(ctx context.Context) (pgx.Tx, error) {
	pool, err := d.Pool(ctx)
	if err != nil {
		return nil, err
	}
	return pool.Begin(ctx)
}

func (d IdentityDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	pool, err := d.Pool(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return pool.Exec(ctx, sql, args...)
}

func (d IdentityDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	pool, err := d.Pool(ctx)
	if err != nil {
		return nil, err
	}
	return pool.Query(ctx, sql, args...)
}

func (d IdentityDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	pool, err := d.Pool(ctx)
	if err != nil {
		return failedRow{err}
	}
	return pool.QueryRow(ctx, sql, args...)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

var _ DBTX = IdentityDB{}
