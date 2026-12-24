//go:build integration

package tenancy

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/testkit"
)

func databaseOf(t *testing.T, db IdentityDB, ctx context.Context) string {
	t.Helper()
	var name string
	require.NoError(t, db.QueryRow(ctx, "SELECT current_database()").Scan(&name))
	return name
}

func identityRouter(t *testing.T, pool *pgxpool.Pool) (*Router, *MemoryRegistry, uuid.UUID) {
	t.Helper()
	tenant := uuid.New()
	secret := "METAP_TEST_IDENTITY_DSN_" + strings.ReplaceAll(tenant.String(), "-", "")
	t.Setenv(secret, testkit.NewDatabaseURL(t))
	registry := NewMemoryRegistry()
	registry.Set(tenant, TenantRouting{
		Status:   StatusActive,
		Strategy: DedicatedDbStrategy(secret),
	})
	return NewRouter(pool, NewRegistryCache(registry), secrets.EnvStore{}), registry, tenant
}

func TestIdentityStaysInTheSharedDatabaseUnlessAskedOtherwise(t *testing.T) {
	pool := testPool(t)
	router, _, tenant := identityRouter(t, pool)
	shared := databaseOf(t, router.IdentityDB(), context.Background())

	ctx := tenantctx.With(context.Background(), tenant)
	require.Equal(t, shared, databaseOf(t, router.IdentityDB(), ctx))
}

func TestIdentityFollowsTheTenantInTheContext(t *testing.T) {
	pool := testPool(t)
	router, _, tenant := identityRouter(t, pool)
	router.KeepIdentityWithTenant()
	shared := databaseOf(t, router.IdentityDB(), context.Background())

	ctx := tenantctx.With(context.Background(), tenant)
	own := databaseOf(t, router.IdentityDB(), ctx)
	require.NotEqual(t, shared, own)

	uctx, unit, err := router.BeginSharedUnit(ctx)
	require.NoError(t, err)
	defer unit.Rollback(ctx)
	var name string
	require.NoError(t, SharedTx(uctx).QueryRow(ctx, "SELECT current_database()").Scan(&name))
	require.Equal(t, own, name, "a unit for identity data runs where the identity data is")
}

func TestIdentityOfATenantThatIsNotServedIsAnErrorNotTheSharedDatabase(t *testing.T) {
	pool := testPool(t)
	for _, status := range []TenantStatus{StatusSuspended, StatusDeleted} {
		router, registry, tenant := identityRouter(t, pool)
		router.KeepIdentityWithTenant()
		registry.Set(tenant, TenantRouting{Status: status, Strategy: DedicatedDbStrategy("unused")})

		ctx := tenantctx.With(context.Background(), tenant)
		var one int
		require.Error(t, router.IdentityDB().QueryRow(ctx, "SELECT 1").Scan(&one))
		_, err := router.IdentityDB().Begin(ctx)
		require.Error(t, err)
	}
}

// awayRegistry is a registry whose database can go away.
type awayRegistry struct {
	TenantRegistry
	away atomic.Bool
}

func (r *awayRegistry) Get(ctx context.Context, id uuid.UUID) (*TenantRouting, error) {
	if r.away.Load() {
		return nil, errors.New("connection refused")
	}
	return r.TenantRegistry.Get(ctx, id)
}

func TestTenantsGoOnWhileTheRegistryIsAway(t *testing.T) {
	pool := testPool(t)
	for _, limit := range []time.Duration{0, time.Hour} {
		_, known, active := identityRouter(t, pool)
		suspended := uuid.New()
		known.Set(
			suspended,
			TenantRouting{Status: StatusSuspended, Strategy: DedicatedDbStrategy("unused")},
		)
		registry := &awayRegistry{TenantRegistry: known}
		cache := NewRegistryCache(registry)
		if limit > 0 {
			cache.KeepWhileAway(limit)
		}
		now := time.Now()
		cache.answers.Now = func() time.Time { return now }
		router := NewRouter(pool, cache, secrets.EnvStore{})
		use := func(tenant uuid.UUID) error {
			_, err := router.PoolFor(context.Background(), tenant)
			return err
		}
		require.NoError(t, use(active))
		require.Error(t, use(suspended))

		registry.away.Store(true)
		now = now.Add(10 * time.Minute)
		if limit == 0 {
			require.ErrorContains(t, use(active), "connection refused")
			continue
		}
		require.NoError(t, use(active))
		require.ErrorContains(
			t,
			use(suspended),
			"connection refused",
			"only what was open stays open",
		)
		require.ErrorContains(t, use(uuid.New()), "connection refused")
	}
}
