// Package split turns a database that holds several tenants (the shared layout before roadmap 128 P3,
// migration 0064) into one that holds a single tenant, so that 0064 can run on it. Run it on a COPY of
// the shared database (createdb -T shared tenant_a), once per tenant.
package split

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Skipped: the registry (control.*), the low-code layer and the reconciler's fleet queue keep their
// tenant_id after 0064 and are not part of a tenant's own data.
const tablesQuery = `
SELECT n.nspname, c.relname
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped
WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'control')
  AND c.relname NOT LIKE 'low\_code\_%' AND c.relname NOT LIKE 'lowcode\_%'
  AND c.relname NOT LIKE 'reconciler\_entity\_%'
  AND c.relname NOT LIKE 'meta\_low\_code\_%' AND c.relname NOT LIKE 'meta\_lowcode\_%'
  AND c.relname NOT LIKE 'meta\_reconciler\_entity\_%'
ORDER BY n.nspname, c.relname`

// Table is one table that carries a tenant_id column.
type Table struct{ Schema, Name string }

func (t Table) String() string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() }

// Tables lists the tables that carry a tenant_id.
func Tables(ctx context.Context, q pgx.Tx) ([]Table, error) {
	rows, err := q.Query(ctx, tablesQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		if err := rows.Scan(&t.Schema, &t.Name); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TenantRows is how many rows of the tenant-carrying tables a tenant owns.
type TenantRows struct {
	Tenant uuid.UUID
	Rows   int64
}

// List reports every tenant id found in the database, with its row count over all tenant tables.
func List(ctx context.Context, pool *pgxpool.Pool) ([]TenantRows, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tables, err := Tables(ctx, tx)
	if err != nil {
		return nil, err
	}
	counts := map[uuid.UUID]int64{}
	for _, t := range tables {
		rows, err := tx.Query(
			ctx,
			fmt.Sprintf("SELECT tenant_id, count(*) FROM %s GROUP BY tenant_id", t),
		)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t, err)
		}
		for rows.Next() {
			var id uuid.UUID
			var n int64
			if err := rows.Scan(&id, &n); err != nil {
				rows.Close()
				return nil, err
			}
			counts[id] += n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := make([]TenantRows, 0, len(counts))
	for id, n := range counts {
		out = append(out, TenantRows{id, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rows > out[j].Rows })
	return out, nil
}

// Result is what Keep deleted, per table.
type Result struct {
	Deleted map[string]int64
	Total   int64
}

// Keep deletes every row whose tenant_id is not keep, from every tenant table. Foreign keys decide
// the order: a delete a foreign key refuses is retried after the others, and Keep fails when a pass
// makes no progress. Without apply nothing is kept: the work is rolled back after being counted.
// Rows with the nil tenant id (the old platform tenant) are deleted too unless it is keep.
func Keep(ctx context.Context, pool *pgxpool.Pool, keep uuid.UUID, apply bool) (Result, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tables, err := Tables(ctx, tx)
	if err != nil {
		return Result{}, err
	}
	res := Result{Deleted: map[string]int64{}}
	pending := tables
	for len(pending) > 0 {
		var failed []Table
		var blocked error
		for _, t := range pending {
			rows, refused, err := deleteOthers(ctx, tx, t, keep)
			if err != nil {
				return res, err
			}
			if refused != nil {
				failed, blocked = append(failed, t), refused
				continue
			}
			res.Deleted[t.Schema+"."+t.Name] += rows
			res.Total += rows
		}
		if len(failed) == len(pending) {
			return res, fmt.Errorf(
				"no table can be emptied first, a foreign key outside the tenant tables still refers to them: %w",
				blocked,
			)
		}
		pending = failed
	}
	if !apply {
		return res, nil
	}
	return res, tx.Commit(ctx)
}

// deleteOthers deletes the rows of every other tenant from t. refused is a foreign key still
// pointing at them: the transaction is left usable and the table can be tried again.
func deleteOthers(
	ctx context.Context,
	tx pgx.Tx,
	t Table,
	keep uuid.UUID,
) (rows int64, refused, err error) {
	if _, err := tx.Exec(ctx, "SAVEPOINT s"); err != nil {
		return 0, nil, err
	}
	tag, err := tx.Exec(
		ctx,
		fmt.Sprintf("DELETE FROM %s WHERE tenant_id IS DISTINCT FROM $1", t),
		keep,
	)
	if err == nil {
		return tag.RowsAffected(), nil, nil
	}
	err = fmt.Errorf("%s: %w", t, err)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23503" {
		return 0, nil, err
	}
	if _, rerr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT s"); rerr != nil {
		return 0, nil, rerr
	}
	return 0, err, nil
}
