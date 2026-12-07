// The read-only question a service asks at boot: does this database have what my entities need?

package reconciler

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/metadata"
)

// SchemaGap is how one entity's table differs from its definition.
type SchemaGap struct {
	// Missing is what the entity needs and the database lacks: it cannot be served properly.
	Missing []string
	// Extra is what the database has beyond the definition (a newer build's index, an old
	// constraint): nothing is lost by serving, though a leftover constraint is still enforced.
	Extra []string
}

// Check compares entity with the database. It changes nothing.
func Check(
	ctx context.Context,
	pool *pgxpool.Pool,
	entity metadata.EntityDefinition,
) (SchemaGap, error) {
	var gap SchemaGap
	desired, err := Compile(entity)
	if err != nil {
		return gap, err
	}
	// The tenant only keys the backfill ledger of a table from before native columns, and such a
	// table is reported as missing whatever its progress.
	actual, err := Introspect(ctx, pool, uuid.Nil, entity.Name, desired.Table)
	if err != nil {
		return gap, err
	}
	if actual == nil {
		gap.Missing = []string{"table " + desired.Table}
		return gap, nil
	}
	if actual.HasLegacyData {
		gap.Missing = []string{fmt.Sprintf("%s: %v", desired.Table, ErrLegacyDataColumn)}
		return gap, nil
	}
	for _, m := range ColumnTypeMismatches(desired, actual) {
		gap.Missing = append(
			gap.Missing,
			fmt.Sprintf("%s.%s is %s, the field needs %s", desired.Table, m.Column, m.Have, m.Want),
		)
	}
	gap.addOps(desired.Table, Diff(desired, actual, nil))
	return gap, nil
}

// addOps reads what a reconcile would do as what is missing and what is extra. An object that
// would be dropped only to be built again is missing, not extra.
func (gap *SchemaGap) addOps(table string, ops []DdlOp) {
	rebuilt := map[string]bool{}
	for _, op := range ops {
		switch op.Kind {
		case OpCreateIndexConcurrently:
			rebuilt[op.IndexName] = true
		case OpAddForeignKeyNotValid:
			rebuilt[op.FkName] = true
		case OpAddUnique:
			rebuilt[op.UniqueName] = true
		}
	}
	for _, op := range ops {
		if missing := missingFor(op, table, rebuilt); missing != "" {
			gap.Missing = append(gap.Missing, missing)
		}
		if extra := extraFor(op, table, rebuilt); extra != "" {
			gap.Extra = append(gap.Extra, extra)
		}
	}
}

func missingFor(op DdlOp, table string, rebuilt map[string]bool) string {
	switch op.Kind {
	case OpAddColumn:
		return "column " + table + "." + op.ColumnName
	case OpCreateIndexConcurrently:
		return "index " + op.IndexName + " on " + table + " (absent, invalid or different)"
	case OpAddForeignKeyNotValid:
		return "foreign key " + op.FkName + " on " + table
	case OpValidateForeignKey:
		if !rebuilt[op.FkName] {
			return "validation of foreign key " + op.FkName + " on " + table
		}
	case OpAddUnique:
		return "unique constraint " + op.UniqueName + " on " + table
	}
	return ""
}

func extraFor(op DdlOp, table string, rebuilt map[string]bool) string {
	switch {
	case op.Kind == OpDropIndexConcurrently && !rebuilt[op.IndexName]:
		return "index " + op.IndexName + " on " + table
	case op.Kind == OpDropForeignKey && !rebuilt[op.FkName]:
		return "foreign key " + op.FkName + " on " + table
	case op.Kind == OpDropUnique && !rebuilt[op.UniqueName]:
		return "unique constraint " + op.UniqueName + " on " + table
	}
	return ""
}
