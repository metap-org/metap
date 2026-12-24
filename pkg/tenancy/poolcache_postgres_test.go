//go:build integration

package tenancy

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestAPoolThatNobodyUsesIsClosed(t *testing.T) {
	ctx := context.Background()
	watch := testkit.NewPostgres(t)
	url := testkit.NewDatabaseURL(t)
	c := newPoolCache(400*time.Millisecond, time.Millisecond)
	open := func(ctx context.Context) (*pgxpool.Pool, error) { return pgxpool.New(ctx, url) }
	cfg, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	connections := func() (n int) {
		require.NoError(t, watch.QueryRow(
			ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = $1`,
			cfg.ConnConfig.Database,
		).Scan(&n))
		return n
	}

	pool, err := c.get(ctx, "a", open)
	require.NoError(t, err)
	// Asking for it again and again keeps it.
	for range 10 {
		again, err := c.get(ctx, "a", open)
		require.NoError(t, err)
		require.Same(t, pool, again)
		require.NoError(t, again.Ping(ctx))
		time.Sleep(100 * time.Millisecond)
	}
	require.Positive(t, connections())

	// So does a connection in use.
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	time.Sleep(time.Second)
	require.Len(t, c.open(), 1)
	require.NoError(t, conn.Ping(ctx))
	conn.Release()

	// Listing the open pools does not.
	require.Eventually(
		t,
		func() bool { return len(c.open()) == 0 },
		5*time.Second,
		20*time.Millisecond,
	)
	require.Eventually(
		t,
		func() bool { return connections() == 0 },
		5*time.Second,
		20*time.Millisecond,
	)

	// And the next use opens a new one.
	pool, err = c.get(ctx, "a", open)
	require.NoError(t, err)
	require.NoError(t, pool.Ping(ctx))
	t.Cleanup(pool.Close)
}
