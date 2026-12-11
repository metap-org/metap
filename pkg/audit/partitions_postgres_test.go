//go:build integration

package audit

import (
	"testing"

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
