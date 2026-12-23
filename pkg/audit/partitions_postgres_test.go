//go:build integration

package audit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestOnlyOneProcessCreatesPartitionsAtATime(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewPostgres(t)

	other, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer other.Release()
	_, err = other.Exec(ctx, `SELECT pg_advisory_lock($1)`, partitionLockKey)
	require.NoError(t, err)

	created, err := EnsurePartitions(ctx, pool, 24)
	require.NoError(t, err)
	require.Zero(t, created, "another process holds the lock, so this round creates nothing")

	_, err = other.Exec(ctx, `SELECT pg_advisory_unlock($1)`, partitionLockKey)
	require.NoError(t, err)

	created, err = EnsurePartitions(ctx, pool, 24)
	require.NoError(t, err)
	require.Positive(t, created)
}

func TestTenantDatabasesInUseGetTheirPartitions(t *testing.T) {
	ctx := t.Context()
	partitions := func(pool *pgxpool.Pool) (n int) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_inherits
			WHERE inhparent = 'meta_audit_trail_entries'::regclass`).Scan(&n))
		return n
	}
	first, second := testkit.NewPostgres(t), testkit.NewPostgres(t)
	broken := testkit.NewPostgres(t)
	broken.Close()
	empty, err := pgxpool.New(ctx, testkit.NewEmptyDatabaseURL(t))
	require.NoError(t, err)
	defer empty.Close()
	before := partitions(first)

	done := ensureTenantPartitions(ctx, []*pgxpool.Pool{broken, empty, first}, nil, time.Hour, 24)
	require.Greater(t, partitions(first), before, "a broken and an empty database do not stop it")
	require.Equal(t, before, partitions(second), "nobody uses it")

	again := ensureTenantPartitions(ctx, []*pgxpool.Pool{first, second}, done, time.Hour, 36)
	require.Equal(t, done[first], again[first], "its turn comes after the interval")
	require.Greater(t, partitions(second), partitions(first))
	require.Len(t, again, 2, "closed pools are forgotten")

	ensureTenantPartitions(ctx, []*pgxpool.Pool{first}, again, 0, 36)
	require.Equal(t, partitions(second), partitions(first))
}
