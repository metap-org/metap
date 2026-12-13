//go:build integration

package action

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/policypg"
	"github.com/metap-org/metap/pkg/query"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

// Two tenants with a database each, behind one service and one router: what one writes, lists, audits
// and queues stays in its own database, and a tenant that is not active is refused before any query.
func TestTwoTenantsOnTheirOwnDatabasesNeverSeeEachOther(t *testing.T) {
	ctx := context.Background()
	shared := testkit.NewPostgres(t)
	registry := tenancy.NewMemoryRegistry()
	dbs := map[uuid.UUID]*pgxpool.Pool{}
	var tenants []uuid.UUID
	for range 2 {
		id := uuid.New()
		url := testkit.NewDatabaseURL(t)
		ref := "METAP_TEST_MT_DSN_" + strings.ReplaceAll(id.String(), "-", "")
		t.Setenv(ref, url)
		pool, err := pgxpool.New(ctx, url)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		ensureCoreTestTables(t, pool)
		reconcileEntities(pool, auditedOrderEntity())
		registry.Set(id, tenancy.TenantRouting{
			Status:   tenancy.StatusActive,
			Strategy: tenancy.DedicatedDbStrategy(ref),
		})
		dbs[id] = pool
		tenants = append(tenants, id)
	}
	a, b := tenants[0], tenants[1]

	router := tenancy.NewRouter(shared, tenancy.NewRegistryCache(registry), secrets.EnvStore{})
	md := metadata.NewMetadataRegistry()
	require.NoError(t, md.Register(auditedOrderEntity()))
	var ptr atomic.Pointer[metadata.MetadataRegistry]
	ptr.Store(md)
	svc := NewService(
		router,
		&ptr,
		permission.NewPermissionService(policypg.NewPostgresPolicyStore(router)),
	)

	rcA, rcB := adminContext(a), adminContext(b)
	name := func(n string) Object { return Object{"name": raw(n)} }
	_, err := svc.Create(ctx, "test.audited_orders", name("only in A"), rcA, nil)
	require.NoError(t, err)

	listed, err := svc.List(ctx, "test.audited_orders", query.ListInput{Limit: 50}, rcA)
	require.NoError(t, err)
	assert.Len(t, listed.Data, 1)
	listed, err = svc.List(ctx, "test.audited_orders", query.ListInput{Limit: 50}, rcB)
	require.NoError(t, err)
	assert.Empty(t, listed.Data, "tenant B sees none of A's records")

	count := func(pool *pgxpool.Pool, sql string) int {
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql).Scan(&n))
		return n
	}
	rows := `SELECT count(*) FROM ` + auditedOrdersTable
	outbox := `SELECT count(*) FROM meta_outbox_events`
	assert.Equal(t, 1, count(dbs[a], rows))
	assert.Equal(t, 0, count(dbs[b], rows))
	assert.Positive(t, count(dbs[a], outbox), "A's events are queued in A's database")
	assert.Equal(t, 0, count(dbs[b], outbox), "nothing of A's reaches B's outbox")
	assert.Equal(t, 0, count(shared, outbox), "nor the shared database")

	// A tenant that is suspended is refused before it touches data; the other keeps working.
	registry.Set(b, tenancy.TenantRouting{
		Status:   tenancy.StatusSuspended,
		Strategy: tenancy.DedicatedDbStrategy("unused"),
	})
	router2 := tenancy.NewRouter(shared, tenancy.NewRegistryCache(registry), secrets.EnvStore{})
	svc2 := NewService(
		router2,
		&ptr,
		permission.NewPermissionService(policypg.NewPostgresPolicyStore(router2)),
	)
	_, err = svc2.Create(ctx, "test.audited_orders", name("late"), rcB, nil)
	require.Error(t, err, "a suspended tenant cannot write")
	assert.Equal(t, 0, count(dbs[b], rows))
	_, err = svc2.Create(ctx, "test.audited_orders", name("still fine"), rcA, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, count(dbs[a], rows))
}
