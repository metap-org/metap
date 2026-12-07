//go:build integration

package app

import (
	"bytes"
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/db/migrate"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/reconciler"
	"github.com/metap-org/metap/pkg/testkit"
)

// The command as a person runs it, on the single connection it opens: anything it did on a second
// one while holding the first would hang here instead of passing on a test's larger pool.
func TestTheMigrateCommandAdoptsAnExistingDatabase(t *testing.T) {
	pool := testkit.NewPostgres(t)
	u, err := url.Parse(testkit.BaseDatabaseURL())
	require.NoError(t, err)
	u.Path = "/" + pool.Config().ConnConfig.Database
	t.Setenv("DATABASE_URL", u.String())

	entities := shop(firstItemFields())
	for _, e := range []metadata.EntityDefinition{entities[1], entities[0]} {
		_, err := reconciler.Reconcile(context.Background(), pool, uuid.Nil, e, nil)
		require.NoError(t, err)
	}
	dir := t.TempDir()
	generate(t, dir, "init", entities, reconciler.GenerateOptions{})
	opts := serviceOptions(dir, entities)
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var out bytes.Buffer
		err := MigrateCommand(ctx, opts, args, &out)
		return out.String(), err
	}
	ledger := func() bool {
		var ok bool
		require.NoError(
			t,
			pool.QueryRow(context.Background(), "SELECT to_regclass('metadata.metap_product_migrations') IS NOT NULL").
				Scan(&ok),
		)
		return ok
	}

	_, err = run("status")
	require.ErrorIs(t, err, ErrSchemaNotReady)
	_, err = run("up", "--dry-run")
	require.NoError(t, err)
	_, err = run("baseline")
	require.ErrorContains(t, err, "repeat with --yes")
	assert.False(t, ledger(), "status, up --dry-run and baseline without --yes change nothing")

	_, err = run("baseline", "--yes")
	require.NoError(t, err)
	out, err := run("status")
	require.NoError(t, err)
	assert.Contains(t, out, "up to date")

	_, err = run("down")
	require.ErrorContains(t, err, "--to", "a rollback names where it goes")
	_, err = run("down", "--steps", "1")
	require.Error(t, err, "counting steps is gone")

	// Undoing the first migration of empty tables loses nothing, but still has to be meant.
	out, err = run("down", "--to", "0")
	require.ErrorIs(t, err, migrate.ErrNotConfirmed)
	assert.Contains(t, out, `DROP TABLE IF EXISTS "migt"."mig_items"`)
	assert.Contains(t, out, `Database "`+pool.Config().ConnConfig.Database+`"`)
	assert.Contains(t, out, "No rows are lost")
	assert.ErrorContains(t, err, "--yes --include-first")
	_, err = run("down", "--to", "0", "--yes")
	require.ErrorContains(t, err, "add --include-first", "--yes alone does not drop every table")

	_, err = pool.Exec(
		context.Background(),
		`INSERT INTO migt.mig_shops DEFAULT VALUES; INSERT INTO migt.mig_shops DEFAULT VALUES`,
	)
	require.NoError(t, err)
	out, err = run("down", "--to", "0")
	require.ErrorIs(t, err, migrate.ErrNotConfirmed)
	assert.Contains(t, out, `table "migt"."mig_shops", 2 row(s)`)
	assert.NotContains(t, out, `table "migt"."mig_items", `, "an empty table loses nothing")
	_, err = run("down", "--to", "0", "--yes", "--include-first")
	require.ErrorContains(t, err, "add --allow-data-loss")
	_, err = run("status")
	require.NoError(t, err, "none of the refused commands ran anything")
	_, err = run("down", "--to", "0", "--yes", "--include-first", "--allow-data-loss")
	require.NoError(t, err)
	// The same command again: there is nothing left to take, instead of one migration more.
	out, err = run("down", "--to", "0", "--yes", "--include-first", "--allow-data-loss")
	require.NoError(t, err)
	assert.Contains(t, out, "nothing to roll back")
	_, err = run("up")
	require.NoError(t, err)
	_, err = run("status")
	require.NoError(t, err)
}
