//go:build integration

package split_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/tenancy/split"
	"github.com/metap-org/metap/pkg/testkit"
)

// Two tenants share a parent/child pair whose foreign key forces the child to go first.
func shared(t *testing.T) (*pgxpool.Pool, uuid.UUID, uuid.UUID) {
	ctx := context.Background()
	pool := testkit.NewPostgres(t)
	a, b := uuid.New(), uuid.New()
	for _, sql := range []string{
		`CREATE SCHEMA st`,
		`CREATE TABLE st.parent (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)`,
		`CREATE TABLE st.child (id uuid PRIMARY KEY, parent_id uuid NOT NULL REFERENCES st.parent(id), tenant_id uuid NOT NULL)`,
	} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	for _, x := range []uuid.UUID{a, b} {
		p := uuid.New()
		_, err := pool.Exec(ctx, `INSERT INTO st.parent VALUES ($1, $2)`, p, x)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO st.child VALUES ($1, $2, $3)`, uuid.New(), p, x)
		require.NoError(t, err)
	}
	return pool, a, b
}

func count(t *testing.T, pool *pgxpool.Pool, table string) int {
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

func TestListShowsEveryTenantInTheDatabase(t *testing.T) {
	pool, a, b := shared(t)
	got, err := split.List(context.Background(), pool)
	require.NoError(t, err)
	ids := map[uuid.UUID]int64{}
	for _, r := range got {
		ids[r.Tenant] = r.Rows
	}
	require.EqualValues(t, 2, ids[a])
	require.EqualValues(t, 2, ids[b])
}

func TestKeepWithoutApplyChangesNothing(t *testing.T) {
	pool, a, _ := shared(t)
	res, err := split.Keep(context.Background(), pool, a, false)
	require.NoError(t, err)
	require.EqualValues(t, 2, res.Deleted["st.parent"]+res.Deleted["st.child"])
	require.Equal(t, 2, count(t, pool, "st.parent"))
	require.Equal(t, 2, count(t, pool, "st.child"))
}

func TestKeepDeletesOtherTenantsRowsChildrenFirst(t *testing.T) {
	pool, a, _ := shared(t)
	res, err := split.Keep(context.Background(), pool, a, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Deleted["st.parent"])
	require.EqualValues(t, 1, res.Deleted["st.child"])
	require.Equal(t, 1, count(t, pool, "st.parent"))
	require.Equal(t, 1, count(t, pool, "st.child"))
}
