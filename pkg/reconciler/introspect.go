// Introspect(actual) -> (*PhysicalSchema, bool) — the actual-state half of the reconcile
// pipeline, read straight from pg_catalog. (nil, false) means the table doesn't exist yet
// (Diff's step 0: emit a CreateTable op).
package reconciler

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Introspect(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID uuid.UUID,
	entityName, table string,
) (*PhysicalSchema, error) {
	// The pg_catalog/information_schema queries below key on schema and table name separately. A
	// bare table_name means the current schema, where CREATE TABLE puts it: a table of that name
	// further down the search_path is another schema's.
	schema, bareTable, qualified := strings.Cut(table, ".")
	lookup := table
	if !qualified {
		bareTable = table
		if err := pool.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
			return nil, fmt.Errorf("current schema for %s: %w", table, err)
		}
		lookup = quoteIdent(schema) + "." + quoteIdent(bareTable)
	}

	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", lookup).
		Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}

	result := EmptySchema(table)
	t := catalogTable{
		pool:      pool,
		schema:    schema,
		name:      bareTable,
		qualified: qualified,
	}
	if err := t.columns(ctx, tenantID, entityName, &result); err != nil {
		return nil, err
	}
	if result.HasLegacyData {
		triggers, err := legacySyncTriggerFields(ctx, pool, schema, bareTable)
		if err != nil {
			return nil, err
		}
		result.LegacySyncTriggers = triggers
	}
	if err := t.indexes(ctx, &result); err != nil {
		return nil, err
	}
	if err := t.constraints(ctx, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// catalogTable is one table as pg_catalog names it. qualified says the declaration named a schema.
type catalogTable struct {
	pool      *pgxpool.Pool
	schema    string
	name      string
	qualified bool
}

type catalogColumn struct {
	name, dataType, isNullable      string
	charLen, numPrecision, numScale *int32
}

func scanColumn(row pgx.CollectableRow) (catalogColumn, error) {
	var c catalogColumn
	err := row.Scan(&c.name, &c.dataType, &c.isNullable, &c.charLen, &c.numPrecision, &c.numScale)
	return c, err
}

func (t catalogTable) columns(
	ctx context.Context,
	tenantID uuid.UUID,
	entityName string,
	result *PhysicalSchema,
) error {
	rows, err := t.pool.Query(
		ctx,
		`SELECT column_name, data_type, is_nullable, character_maximum_length, numeric_precision, numeric_scale
		 FROM information_schema.columns WHERE table_schema = $2 AND table_name = $1`,
		t.name,
		t.schema,
	)
	if err != nil {
		return err
	}
	columns, err := pgx.CollectRows(rows, scanColumn)
	if err != nil {
		return err
	}
	// The pre-Phase-106 payload: not a column Diff manages, only a fact about the table.
	result.HasLegacyData = slices.ContainsFunc(columns, func(c catalogColumn) bool {
		return c.name == legacyDataColumn
	})
	frameworkNames := FrameworkColumnNames()
	for _, c := range columns {
		if c.name == legacyDataColumn {
			continue
		}
		origin := ColumnOrigin{Kind: OriginFramework}
		if !slices.Contains(frameworkNames, c.name) {
			// Backfilled only matters while the legacy data column still exists; on a native
			// table there is nothing to copy from. The ledger is the single source here — a
			// column is "done" when its backfill recorded completion.
			completed := true
			if result.HasLegacyData {
				completed, err = isBackfillCompleted(
					ctx,
					t.pool,
					tenantID,
					entityName,
					BackfillOpID(result.Table, c.name),
				)
				if err != nil {
					return err
				}
			}
			origin = ColumnOrigin{
				Kind:       OriginNative,
				Backfilled: completed,
			}
		}
		result.Columns[c.name] = ColumnSpec{
			SQLType:  pgTypeToShort(c.dataType, c.charLen, c.numPrecision, c.numScale),
			Nullable: c.isNullable == "YES",
			Origin:   origin,
		}
	}
	return nil
}

func (t catalogTable) indexes(ctx context.Context, result *PhysicalSchema) error {
	rows, err := t.pool.Query(
		ctx,
		`SELECT ix.relname AS index_name, pg_get_indexdef(ix.oid) AS indexdef, i.indisvalid, i.indisunique, am.amname
		 FROM pg_index i
		 JOIN pg_class ix ON ix.oid = i.indexrelid
		 JOIN pg_class tbl ON tbl.oid = i.indrelid
		 JOIN pg_am am ON am.oid = ix.relam
		 JOIN pg_namespace ns ON ns.oid = tbl.relnamespace
		 WHERE tbl.relname = $1 AND ns.nspname = $2 AND NOT i.indisprimary`,
		t.name,
		t.schema,
	)
	if err != nil {
		return err
	}
	var indexName, indexdef, amname string
	var valid, unique bool
	_, err = pgx.ForEachRow(
		rows,
		[]any{&indexName, &indexdef, &valid, &unique, &amname},
		func() error {
			expression, whereClause := extractIndexExpressionAndWhere(indexdef)
			using := ""
			if amname != "btree" {
				using = amname
			}
			result.Indexes[indexName] = IndexSpec{
				Expression:  expression,
				Unique:      unique,
				Using:       using,
				Valid:       valid,
				WhereClause: whereClause,
			}
			return nil
		},
	)
	return err
}

// catalogConstraint is one foreign key or unique constraint row. refTable/refSchema are NULL for a
// unique constraint: confrelid is 0, so the LEFT JOINs match nothing.
type catalogConstraint struct {
	name, kind, onDelete string
	validated            bool
	cols, refCols        []string
	refTable, refSchema  *string
}

func (t catalogTable) constraints(ctx context.Context, result *PhysicalSchema) error {
	rows, err := t.pool.Query(ctx,
		`SELECT c.conname, c.contype::text AS contype, c.convalidated,
		        array(SELECT a.attname FROM unnest(c.conkey) WITH ORDINALITY k(num, pos)
		              JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.num ORDER BY k.pos) AS cols,
		        ref.relname AS ref_table,
		        refns.nspname AS ref_schema,
		        array(SELECT a.attname FROM unnest(c.confkey) WITH ORDINALITY k(num, pos)
		              JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.num ORDER BY k.pos) AS ref_cols,
		        c.confdeltype::text AS confdeltype
		 FROM pg_constraint c
		 JOIN pg_class tbl ON tbl.oid = c.conrelid
		 JOIN pg_namespace ns ON ns.oid = tbl.relnamespace
		 LEFT JOIN pg_class ref ON ref.oid = c.confrelid
		 LEFT JOIN pg_namespace refns ON refns.oid = ref.relnamespace
		 WHERE tbl.relname = $1 AND ns.nspname = $2 AND c.contype IN ('f', 'u')`,
		t.name, t.schema)
	if err != nil {
		return err
	}
	var c catalogConstraint
	scans := []any{
		&c.name,
		&c.kind,
		&c.validated,
		&c.cols,
		&c.refTable,
		&c.refSchema,
		&c.refCols,
		&c.onDelete,
	}
	_, err = pgx.ForEachRow(rows, scans, func() error {
		if c.kind == "u" {
			result.Uniques[c.name] = UniqueSpec{Columns: c.cols}
			return nil
		}
		result.ForeignKeys[c.name] = t.foreignKey(c)
		return nil
	})
	return err
}

func (t catalogTable) foreignKey(c catalogConstraint) FkSpec {
	// RefTable must be written as Compile writes it (qualified like the table itself), or
	// Diff would see every FK's RefTable as "changed" on every pass and never converge.
	refTable := ""
	if c.refTable != nil {
		refTable = *c.refTable
	}
	if c.refSchema != nil && (t.qualified || *c.refSchema != t.schema) {
		refTable = *c.refSchema + "." + refTable
	}
	spec := FkSpec{
		RefTable:  refTable,
		OnDelete:  onDeleteFromChar(c.onDelete),
		Validated: c.validated,
	}
	// A pair is (scope, reference), as buildAddFkSQL writes it.
	if len(c.cols) == 2 && len(c.refCols) == 2 {
		spec.ScopeColumn = c.cols[0]
		if c.refCols[0] != c.cols[0] {
			spec.ScopeColumn += "/" + c.refCols[0] // not one of ours: differs from any desired key
		}
		c.cols, c.refCols = c.cols[1:], c.refCols[1:]
	}
	spec.Column, spec.RefColumn = first(c.cols), first(c.refCols)
	return spec
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func BackfillOpID(table, column string) string {
	return fmt.Sprintf("backfill:%s:%s", table, column)
}

// legacySyncTriggerFields lists the fields that still have a pre-Phase-106 sync trigger on this
// table (trg_sync_{bareTable}_{field}), so Diff can drop them.
func legacySyncTriggerFields(
	ctx context.Context,
	pool *pgxpool.Pool,
	schema, bareTable string,
) ([]string, error) {
	prefix := "trg_sync_" + bareTable + "_"
	rows, err := pool.Query(ctx,
		`SELECT t.tgname FROM pg_trigger t
		 JOIN pg_class c ON c.oid = t.tgrelid
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = $1 AND c.relname = $2 AND NOT t.tgisinternal AND t.tgname LIKE $3
		 ORDER BY t.tgname`, schema, bareTable, strings.ReplaceAll(prefix, "_", "\\_")+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var fields []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		fields = append(fields, strings.TrimPrefix(name, prefix))
	}
	return fields, rows.Err()
}

func isBackfillCompleted(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID uuid.UUID,
	entityName, opID string,
) (bool, error) {
	var completed *bool
	err := pool.QueryRow(ctx,
		`SELECT completed FROM meta_reconciler_backfill_progress
		 WHERE entity_name = $1 AND op_id = $2`,
		entityName, opID).Scan(&completed)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return false, nil
		}
		return false, err
	}
	return completed != nil && *completed, nil
}

func onDeleteFromChar(confdeltype string) OnDelete {
	switch confdeltype {
	case "c":
		return OnDeleteCascade
	case "n":
		return OnDeleteSetNull
	default:
		return OnDeleteRestrict
	}
}

// pgTypeToShort reconstructs the short type string Compile uses ("varchar(120)", "timestamptz",
// "numeric(18,4)", ...) from information_schema.columns' verbose SQL-standard names, so both
// sides of Diff's column comparison speak the same vocabulary.
func pgTypeToShort(dataType string, charLen, numericPrecision, numericScale *int32) string {
	switch dataType {
	case "character varying":
		if charLen != nil {
			return fmt.Sprintf("varchar(%d)", *charLen)
		}
		return "varchar"
	case "timestamp with time zone":
		return "timestamptz"
	case "numeric":
		if numericPrecision != nil && numericScale != nil {
			return fmt.Sprintf("numeric(%d,%d)", *numericPrecision, *numericScale)
		}
		return "numeric"
	default:
		return dataType
	}
}

// extractIndexExpressionAndWhere: pg_get_indexdef returns the *whole* CREATE INDEX ... statement
// — this only wants the column/expression list (plus any trailing opclass, which sits *outside*
// the expression's own parens) and, separately, a partial index's WHERE predicate. Format is
// always "... USING <method> (<expr>)[ <opclass>][ WHERE (<predicate>)]".
func extractIndexExpressionAndWhere(indexdef string) (string, string) {
	const usingMarker = " USING "
	usingPos := strings.Index(indexdef, usingMarker)
	if usingPos < 0 {
		return indexdef, ""
	}
	afterUsing := indexdef[usingPos+len(usingMarker):]
	parenStart := strings.IndexByte(afterUsing, '(')
	if parenStart < 0 {
		return strings.TrimSpace(afterUsing), ""
	}
	exprRegion := afterUsing[parenStart:]
	parenEnd := matchingCloseParen(exprRegion)
	if parenEnd < 0 {
		return strings.TrimSpace(afterUsing), ""
	}
	parenExpr := exprRegion[:parenEnd+1]
	rest := strings.TrimSpace(exprRegion[parenEnd+1:])
	if predicate, ok := strings.CutPrefix(rest, "WHERE "); ok {
		return parenExpr, strings.TrimSpace(predicate)
	}
	if rest == "" {
		return parenExpr, ""
	}
	// No WHERE — rest is a trailing opclass (gin_trgm_ops); belongs on the expression side.
	return parenExpr + " " + rest, ""
}

// matchingCloseParen finds the index (into s) of the ')' that closes the '(' at s's start,
// accounting for nesting — s must start with '('. Returns -1 if not found.
func matchingCloseParen(s string) int {
	depth := 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}
