//go:build integration

package reconciler

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/stretchr/testify/require"
)

// bareEntities are a parent and a child whose table names carry no schema: they live in whatever
// schema the connection is in.
func bareEntities(indexedTitle bool) []metadata.EntityDefinition {
	sku := plainField("sku", metadata.KindString)
	sku.Unique = boolp(true)
	sku.Searchable = boolp(true)
	parent := testEntity("test.bare_parents", []metadata.EntityField{sku})
	parent.TableName = TableNameFor(parent.Name)

	ref := plainField("parentId", metadata.KindReference)
	ref.RefEntity = strp(parent.Name)
	title := plainField("title", metadata.KindString)
	title.Indexed = boolp(indexedTitle)
	child := testEntity("test.bare_children", []metadata.EntityField{ref, title})
	child.TableName = TableNameFor(child.Name)
	return []metadata.EntityDefinition{parent, child}
}

// schemaPoolFor is pool with schema as its current schema. public stays on the path, as for any
// connection that needs pg_trgm's operator class.
func schemaPoolFor(t *testing.T, pool *pgxpool.Pool, schema string) *pgxpool.Pool {
	t.Helper()
	_, err := pool.Exec(context.Background(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	out, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(out.Close)
	return out
}

func schemasHolding(t *testing.T, pool *pgxpool.Pool, table string) []string {
	t.Helper()
	var schemas []string
	require.NoError(t, pool.QueryRow(
		context.Background(),
		`SELECT coalesce(array_agg(table_schema::text ORDER BY table_schema), '{}') FROM information_schema.tables WHERE table_name = $1`,
		table,
	).Scan(&schemas))
	return schemas
}

func requireConverges(t *testing.T, pool *pgxpool.Pool, entities []metadata.EntityDefinition) {
	t.Helper()
	ctx, tenant := context.Background(), uuid.New()
	for _, e := range entities {
		_, err := Reconcile(ctx, pool, tenant, e, nil)
		require.NoError(t, err)
	}
	for _, e := range entities {
		again, err := Reconcile(ctx, pool, tenant, e, nil)
		require.NoError(t, err)
		require.Equal(t, 0, again.OpsApplied, "%s must converge", e.Name)
	}
}

func TestUnqualifiedTableNameLivesInTheCurrentSchema(t *testing.T) {
	pool := reconcilerTestPool(t)
	ctx := context.Background()

	requireConverges(t, pool, bareEntities(true))
	require.Equal(t, []string{"public"}, schemasHolding(t, pool, "test_bare_children"))

	// A second schema gets its own tables although public, later on its search_path, has them.
	other := schemaPoolFor(t, pool, "tenant_b")
	requireConverges(t, other, bareEntities(true))
	require.Equal(t, []string{"public", "tenant_b"}, schemasHolding(t, pool, "test_bare_children"))

	var referenced string
	require.NoError(t, pool.QueryRow(
		ctx,
		`SELECT n.nspname FROM pg_constraint c JOIN pg_class t ON t.oid = c.confrelid JOIN pg_namespace n ON n.oid = t.relnamespace
		 WHERE c.conname = 'fk_test_bare_children_parentId' AND c.conrelid = 'tenant_b.test_bare_children'::regclass`,
	).Scan(&referenced))
	require.Equal(t, "tenant_b", referenced, "a reference stays inside its own schema")

	// Dropping an index in one schema leaves the other's alone.
	requireConverges(t, other, bareEntities(false))
	var holders []string
	require.NoError(t, pool.QueryRow(
		ctx,
		`SELECT array_agg(schemaname::text) FROM pg_indexes WHERE indexname = 'idx_test_bare_children_title'`,
	).Scan(&holders))
	require.Equal(t, []string{"public"}, holders)
}

func TestGeneratedMigrationForUnqualifiedTablesAppliesToAnySchema(t *testing.T) {
	pool := reconcilerTestPool(t)
	ctx := context.Background()

	script, err := Generate(bareEntities(true), Snapshot{}, GenerateOptions{})
	require.NoError(t, err)
	up := strings.Join(script.Up, ";\n")
	require.NotContains(t, up, "CREATE SCHEMA")
	require.NotContains(t, up, `""`)

	other := schemaPoolFor(t, pool, "tenant_c")
	for _, statement := range script.Up {
		_, err := other.Exec(ctx, statement)
		require.NoError(t, err, statement)
	}
	require.Equal(t, []string{"tenant_c"}, schemasHolding(t, pool, "test_bare_parents"))
	requireConverges(t, other, bareEntities(true))

	// A rename and the way back run too.
	renamed := bareEntities(true)
	renamed[1].Fields[1].Name = "label"
	change, err := Generate(
		renamed,
		script.Next,
		GenerateOptions{
			Renames: []Rename{{Table: "test_bare_children", From: "title", To: "label"}},
		},
	)
	require.NoError(t, err)
	for _, statements := range [][]string{change.Up, change.Down, script.Down} {
		for _, statement := range statements {
			_, err := other.Exec(ctx, statement)
			require.NoError(t, err, statement)
		}
	}
	require.Empty(t, schemasHolding(t, pool, "test_bare_parents"))
}
