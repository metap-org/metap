//go:build integration

package tenancy

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func probeTable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(
		context.Background(),
		"CREATE TABLE IF NOT EXISTS public.unit_probe (n int)",
	)
	require.NoError(t, err)
	t.Cleanup(func() { pool.Exec(context.Background(), "DROP TABLE IF EXISTS public.unit_probe") })
}

// inTransaction says whether two statements see the same start of a transaction.
func inTransaction(t *testing.T, tx pgx.Tx) bool {
	t.Helper()
	var first, second any
	require.NoError(t, tx.QueryRow(context.Background(), "SELECT now()").Scan(&first))
	require.NoError(t, tx.QueryRow(context.Background(), "SELECT now()").Scan(&second))
	return first == second
}

func TestAViewOfADatabaseOfItsOwnIsNoTransaction(t *testing.T) {
	pool := testPool(t)
	router, tenant := dedicatedRouter(t, pool)
	ctx := context.Background()

	view, err := router.View(ctx, tenant)
	require.NoError(t, err)
	require.False(t, inTransaction(t, view))
	require.NoError(t, view.Commit(ctx))

	require.ErrorIs(t, view.Commit(ctx), pgx.ErrTxClosed)
	require.ErrorIs(t, view.Rollback(ctx), pgx.ErrTxClosed)
	require.ErrorIs(t, view.QueryRow(ctx, "SELECT 1").Scan(new(int)), pgx.ErrTxClosed)
	_, err = view.Query(ctx, "SELECT 1")
	require.ErrorIs(t, err, pgx.ErrTxClosed)

	own, err := router.PoolFor(ctx, tenant)
	require.NoError(t, err)
	require.Zero(t, own.Stat().AcquiredConns(), "the connection is back")

	view, err = router.View(ctx, tenant)
	require.NoError(t, err)
	_, err = view.Exec(ctx, "SELECT no_such_function()")
	require.Error(t, err)
	require.NoError(t, view.QueryRow(ctx, "SELECT 1").Scan(new(int)), "an error ends nothing")
	require.NoError(t, view.Rollback(ctx))
}

func TestAViewOfASchemaIsATransaction(t *testing.T) {
	view, err := testRouter(testPool(t)).View(context.Background(), uuid.New())
	require.NoError(t, err)
	defer view.Rollback(context.Background())
	require.True(t, inTransaction(t, view))
}

func TestAViewInAUnitSeesWhatTheUnitWrote(t *testing.T) {
	pool := testPool(t)
	probeTable(t, pool)
	router, tenant := dedicatedRouter(t, pool)
	for name, plain := range map[string]bool{"with savepoints": false, "without": true} {
		t.Run(name, func(t *testing.T) {
			ctx, unit, err := router.BeginUnit(context.Background(), tenant)
			require.NoError(t, err)
			defer unit.Rollback(context.Background())
			if plain {
				ctx = WithoutSavepoints(ctx)
			}
			_, err = unit.Tx().Exec(ctx, "INSERT INTO public.unit_probe VALUES (1)")
			require.NoError(t, err)
			view, err := router.View(ctx, tenant)
			require.NoError(t, err)
			var n int
			require.NoError(
				t,
				view.QueryRow(ctx, "SELECT count(*) FROM public.unit_probe").Scan(&n),
			)
			require.Equal(t, 1, n)
			// Whoever found nothing gives up its view, and that is no failure of the unit.
			require.NoError(t, view.Rollback(ctx))
			_, err = unit.Tx().Exec(ctx, "DELETE FROM public.unit_probe")
			require.NoError(t, err)
			require.NoError(t, unit.Commit(ctx))
		})
	}
}

func TestAUnitWithoutSavepointsKeepsAllOrNothing(t *testing.T) {
	pool := testPool(t)
	probeTable(t, pool)
	router, tenant := dedicatedRouter(t, pool)
	write := func(ctx context.Context, n int) pgx.Tx {
		tx, err := router.Begin(ctx, tenant)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, "INSERT INTO public.unit_probe VALUES ($1)", n)
		require.NoError(t, err)
		return tx
	}

	ctx, unit, err := router.BeginUnit(context.Background(), tenant)
	require.NoError(t, err)
	ctx = WithoutSavepoints(ctx)
	require.NoError(t, write(ctx, 1).Commit(ctx))
	last := write(ctx, 2)
	require.NoError(t, last.Commit(ctx))
	require.ErrorIs(
		t,
		last.Rollback(ctx),
		pgx.ErrTxClosed,
		"a deferred rollback after the commit spoils nothing",
	)
	require.Zero(t, probeCount(t, pool))
	require.NoError(t, unit.Commit(ctx))
	require.Equal(t, 2, probeCount(t, pool))

	ctx, unit, err = router.BeginUnit(context.Background(), tenant)
	require.NoError(t, err)
	ctx = WithoutSavepoints(ctx)
	told := false
	OnCommit(ctx, func() { told = true })
	require.NoError(t, write(ctx, 3).Commit(ctx))
	require.NoError(t, write(ctx, 4).Rollback(ctx))
	require.ErrorIs(t, unit.Commit(ctx), ErrUnitSpoiled)
	require.False(t, told)
	require.Equal(t, 2, probeCount(t, pool), "also not what went well")
}

// dedicatedRouter has a tenant whose database of its own is the one behind pool.
func dedicatedRouter(t *testing.T, pool *pgxpool.Pool) (*Router, uuid.UUID) {
	t.Helper()
	tenant := uuid.New()
	secret := "METAP_TEST_DEDICATED_DSN_" + strings.ReplaceAll(tenant.String(), "-", "")
	t.Setenv(secret, pool.Config().ConnString())
	insertDedicatedTenant(t, pool, tenant, secret)
	t.Cleanup(func() { cleanupTenant(pool, tenant) })
	return testRouter(pool), tenant
}
