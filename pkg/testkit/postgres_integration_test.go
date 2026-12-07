//go:build integration

package testkit_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestNewPostgresGivesEachCallerAnIsolatedMigratedDatabase(t *testing.T) {
	ctx := context.Background()
	a := testkit.NewPostgres(t)
	b := testkit.NewPostgres(t)

	var nameA, nameB string
	require.NoError(t, a.QueryRow(ctx, `SELECT current_database()`).Scan(&nameA))
	require.NoError(t, b.QueryRow(ctx, `SELECT current_database()`).Scan(&nameB))
	require.NotEqual(t, nameA, nameB)

	// Migrated: the role table every permission check reads exists, and starts empty.
	tenant, user := uuid.New(), uuid.New()
	testkit.SeedRole(t, a, tenant, user, "admin")

	var inA, inB int
	require.NoError(t, a.QueryRow(ctx, `SELECT count(*) FROM meta_user_roles`).Scan(&inA))
	require.NoError(t, b.QueryRow(ctx, `SELECT count(*) FROM meta_user_roles`).Scan(&inB))
	require.Equal(t, 1, inA)
	require.Equal(t, 0, inB)
}

func TestNewEmptyDatabaseURLHasNoMigrationsApplied(t *testing.T) {
	ctx := context.Background()
	url := testkit.NewEmptyDatabaseURL(t)
	conn, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer conn.Close(ctx)

	var hasUsers bool
	require.NoError(
		t,
		conn.QueryRow(ctx, `SELECT to_regclass('meta_users') IS NOT NULL`).Scan(&hasUsers),
	)
	require.False(t, hasUsers)
}

// There is no metadata or control schema any more: every platform table is a meta_* table in the
// connection's own schema, found through the default search_path.
func TestMigratedDatabaseHoldsPlatformTablesWithoutSchemas(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM meta_users`).Scan(&n))
	var schemas int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname IN ('metadata', 'control')`).
			Scan(&schemas),
	)
	require.Zero(t, schemas)
}
