//go:build integration

package reconciler

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/testkit"
	"github.com/stretchr/testify/require"
)

func TestQuarantineMovesBadRowsAndLeavesReferencedOnes(t *testing.T) {
	ctx := context.Background()
	pool := testkit.NewPostgres(t)
	_, err := pool.Exec(ctx, `
		CREATE TABLE things (id uuid PRIMARY KEY, qty text);
		CREATE TABLE parts (thing uuid REFERENCES things(id));`)
	require.NoError(t, err)
	good, bad, referenced := uuid.New(), uuid.New(), uuid.New()
	for id, qty := range map[uuid.UUID]string{good: "1", bad: "x", referenced: "y"} {
		_, err = pool.Exec(ctx, "INSERT INTO things VALUES ($1, $2)", id, qty)
		require.NoError(t, err)
	}
	_, err = pool.Exec(ctx, "INSERT INTO parts VALUES ($1)", referenced)
	require.NoError(t, err)

	outcome, err := QuarantineBadRows(
		ctx,
		pool,
		uuid.Nil,
		"things",
		"t.qty !~ '^[0-9]+$'",
		"m1",
		"bad",
	)
	require.NoError(t, err)
	require.Equal(t, QuarantineOutcome{Quarantined: 1, SkippedReferenced: 1}, outcome)

	var left []uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, "SELECT array_agg(id) FROM things").Scan(&left))
	require.ElementsMatch(t, []uuid.UUID{good, referenced}, left)

	var moved uuid.UUID
	var original, migration string
	require.NoError(t, pool.QueryRow(
		ctx,
		"SELECT id, original_data->>'qty', migration_id FROM "+quoteQualifiedIdent(
			QuarantineTableName("things"),
		),
	).Scan(&moved, &original, &migration))
	require.Equal(t, bad, moved)
	require.Equal(t, "x", original)
	require.Equal(t, "m1", migration)
}
