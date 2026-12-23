//go:build integration

package tenancy

import (
	"context"
	"strings"
	"testing"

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
