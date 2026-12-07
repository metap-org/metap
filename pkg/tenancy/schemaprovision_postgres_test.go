//go:build integration

package tenancy

import (
	"context"
	"regexp"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/migrations"
	"github.com/metap-org/metap/pkg/db/migrate"
)

// What a schema holds that a migrated database's public schema also holds: the platform's columns,
// keys and indexes, constraints and functions, with the schema name taken out. Monthly audit partitions
// are left out (they depend on the date) and so is the migration ledger.
func structureOf(t *testing.T, pool *pgxpool.Pool, schema string) []string {
	t.Helper()
	ctx := context.Background()
	const tables = `c.relname LIKE 'meta\_%' AND c.relname !~ '_20[0-9]{4}$' AND c.relname !~ '_default$'`
	queries := []string{
		`SELECT 'col ' || c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod) || ' ' || a.attnotnull::text
		   || ' ' || coalesce(pg_get_expr(d.adbin, d.adrelid), '')
		 FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		 LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		 WHERE n.nspname = $1 AND a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r','p') AND ` + tables,
		// The predicate of a partial index is compared as present or absent: Postgres prints one expression
		// two ways depending on whether it came from the migration or from a dump.
		`SELECT 'idx ' || regexp_replace(replace(pg_get_indexdef(i.indexrelid), $1 || '.', ''), ' WHERE .*$', '') || ' partial=' || (i.indpred IS NOT NULL)::text
		 FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = $1 AND ` + tables,
		`SELECT 'con ' || c.relname || ' ' || k.conname || ' ' || replace(pg_get_constraintdef(k.oid), $1 || '.', '')
		 FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = $1 AND k.contype IN ('f','c','u') AND ` + tables,
		`SELECT 'fn ' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')'
		 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1 AND p.proname LIKE 'meta\_%'`,
	}
	var out []string
	for _, q := range queries {
		rows, err := pool.Query(ctx, q, schema)
		require.NoError(t, err)
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
	}
	// Sorted so the order the database returns things in does not matter.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// The baseline is generated from a migrated database; a migration added without regenerating it would
// give every new schema tenant an older platform than the databases have. This fails then.
func TestTheBaselineHoldsWhatTheMigrationsBuild(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	require.NoError(t, ProvisionSchema(ctx, pool, "t_baselinecheck"))

	migrated := structureOf(t, pool, "public")
	fromBaseline := structureOf(t, pool, "t_baselinecheck")
	require.NotEmpty(t, migrated)
	require.Equal(
		t,
		migrated,
		fromBaseline,
		"the baseline is behind the migrations: run `dev-tools gen-baseline` on a migrated database",
	)

	ms, err := migrate.LoadMigrationsFS(migrations.FS)
	require.NoError(t, err)
	m := regexp.MustCompile(`baseline-version: (\d+)`).FindStringSubmatch(migrations.Baseline)
	require.NotNil(t, m)
	version, _ := strconv.ParseInt(m[1], 10, 64)
	require.Equal(
		t,
		ms[len(ms)-1].Version,
		version,
		"the baseline names an older migration than the latest one",
	)
}

func TestProvisioningTheSameSchemaTwiceChangesNothing(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	require.NoError(t, ProvisionSchema(ctx, pool, "t_twice"))
	_, err := pool.Exec(
		ctx,
		`INSERT INTO t_twice.meta_users (id, email, display_name, status) VALUES (gen_random_uuid(), 'a@x.io', 'a', 'active')`,
	)
	require.NoError(t, err)
	require.NoError(t, ProvisionSchema(ctx, pool, "t_twice"))
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM t_twice.meta_users`).Scan(&n))
	require.Equal(t, 1, n)
}

func TestAProvisionedSchemaHasTheBuiltInRolesAndRecordedMigrations(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	require.NoError(t, ProvisionSchema(ctx, pool, "t_seed"))
	var roles, recorded int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM t_seed.meta_roles WHERE builtin`).Scan(&roles),
	)
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM t_seed.metap_go_migrations`).Scan(&recorded),
	)
	ms, _ := migrate.LoadMigrationsFS(migrations.FS)
	require.Equal(t, 2, roles)
	require.Equal(t, len(ms), recorded)
	var parts int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 't_seed' AND c.relname ~ '^meta_audit_trail_entries_20'`).
			Scan(&parts),
	)
	require.GreaterOrEqual(t, parts, 12)
}

func TestAMaliciousSchemaNameIsNotProvisioned(t *testing.T) {
	pool := testPool(t)
	require.Error(t, ProvisionSchema(context.Background(), pool, `x"; DROP TABLE meta_users; --`))
}

// The isolation that matters: two tenants in two schemas of one database never see each other's rows,
// through a transaction (Begin) or a pool (PoolFor), and neither sees the shared public tables.
func TestTenantsInSeparateSchemasNeverSeeEachOthersRows(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	router := testRouter(pool)

	type tenant struct {
		id     uuid.UUID
		schema string
		email  string
	}
	tenants := []tenant{
		{uuid.New(), "t_leaka", "a@a.io"},
		{uuid.New(), "t_leakb", "b@b.io"},
	}
	// A row in the shared public table too: a tenant that fell back to public would see it.
	_, err := pool.Exec(
		ctx,
		`INSERT INTO meta_users (id, email, display_name, status) VALUES (gen_random_uuid(), 'public@x.io', 'p', 'active')`,
	)
	require.NoError(t, err)

	for _, tn := range tenants {
		require.NoError(t, ProvisionSchema(ctx, pool, tn.schema))
		s := tn.schema
		insertTenant(t, pool, tn.id, "schema", &s, "active")
		tx, err := router.Begin(ctx, tn.id)
		require.NoError(t, err)
		_, err = tx.Exec(
			ctx,
			`INSERT INTO meta_users (id, email, display_name, status) VALUES (gen_random_uuid(), $1, 'x', 'active')`,
			tn.email,
		)
		require.NoError(t, err)
		_, err = tx.Exec(
			ctx,
			`INSERT INTO meta_user_roles (user_id, role) SELECT id, 'admin' FROM meta_users WHERE email = $1`,
			tn.email,
		)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
	}

	for _, tn := range tenants {
		// Through a transaction.
		tx, err := router.Begin(ctx, tn.id)
		require.NoError(t, err)
		rows, err := tx.Query(ctx, `SELECT email FROM meta_users ORDER BY email`)
		require.NoError(t, err)
		var got []string
		for rows.Next() {
			var e string
			require.NoError(t, rows.Scan(&e))
			got = append(got, e)
		}
		rows.Close()
		require.NoError(t, tx.Rollback(ctx))
		require.Equal(
			t,
			[]string{tn.email},
			got,
			"tenant %s must see only its own users",
			tn.schema,
		)

		// Through the tenant's pool.
		p, err := router.PoolFor(ctx, tn.id)
		require.NoError(t, err)
		var n int
		require.NoError(
			t,
			p.QueryRow(ctx, `SELECT count(*) FROM meta_users WHERE email <> $1`, tn.email).Scan(&n),
		)
		require.Zero(t, n, "tenant %s's pool must not reach another schema or public", tn.schema)
		var roles int
		require.NoError(t, p.QueryRow(ctx, `SELECT count(*) FROM meta_user_roles`).Scan(&roles))
		require.Equal(t, 1, roles)
	}

	// The shared pool sees only the public row.
	var publicEmails []string
	rows, err := pool.Query(ctx, `SELECT email FROM meta_users`)
	require.NoError(t, err)
	for rows.Next() {
		var e string
		require.NoError(t, rows.Scan(&e))
		publicEmails = append(publicEmails, e)
	}
	rows.Close()
	require.Equal(t, []string{"public@x.io"}, publicEmails)
}

// A transaction on a pooled connection must hand the connection back without its schema: with one
// connection, tenant A's transaction is followed by a plain query that must see public, then by B's.
func TestTheSchemaDoesNotFollowAConnectionToTheNextCaller(t *testing.T) {
	t.Setenv("METAP_TEST_POOL_MAX", "1")
	pool := testPool(t)
	ctx := context.Background()
	router := testRouter(pool)
	a, b := uuid.New(), uuid.New()
	for id, schema := range map[uuid.UUID]string{a: "t_conna", b: "t_connb"} {
		require.NoError(t, ProvisionSchema(ctx, pool, schema))
		s := schema
		insertTenant(t, pool, id, "schema", &s, "active")
	}
	txA, err := router.Begin(ctx, a)
	require.NoError(t, err)
	_, err = txA.Exec(
		ctx,
		`INSERT INTO meta_users (id, email, display_name, status) VALUES (gen_random_uuid(), 'only-a@x.io', 'a', 'active')`,
	)
	require.NoError(t, err)
	require.NoError(t, txA.Commit(ctx))

	var inPublic int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_users WHERE email = 'only-a@x.io'`).
			Scan(&inPublic),
	)
	require.Zero(t, inPublic, "a plain query after tenant A's transaction must not see A's schema")

	txB, err := router.Begin(ctx, b)
	require.NoError(t, err)
	var inB int
	require.NoError(t, txB.QueryRow(ctx, `SELECT count(*) FROM meta_users`).Scan(&inB))
	require.NoError(t, txB.Rollback(ctx))
	require.Zero(t, inB, "tenant B must not see A's row on the same connection")
}
