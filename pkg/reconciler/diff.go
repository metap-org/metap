// Diff(desired, actual, renames) -> []DdlOp — compares two PhysicalSchema values (never an
// EntityDefinition against raw pg_catalog), normalizing expressions at comparison time so
// Postgres's own canonicalization of what was typed never false-positives a rebuild.
package reconciler

import "sort"

// DdlOpKind discriminates DdlOp's variants — Go has no sum type, so DdlOp is a flat struct with
// a Kind tag and only the fields that variant actually uses populated (mirroring the pattern
// this port already uses for permission.PolicyCondition / crud.ServiceResult).
type DdlOpKind int

const (
	OpCreateTable DdlOpKind = iota
	OpAddColumn
	OpRenameColumn
	// OpDropSyncTrigger removes a pre-Phase-106 trigger (and its function) that copied
	// data ->> field into a real column. Such a trigger would overwrite a natively written
	// column with NULL, so it must go before native writes start. Idempotent.
	OpDropSyncTrigger
	// OpBackfillColumn is a checkpointed, resumable copy of data ->> field into a native column
	// on a table that still has the legacy data column. OpID keys
	// meta_reconciler_backfill_progress.
	OpBackfillColumn
	OpCreateIndexConcurrently
	OpDropIndexConcurrently
	OpAddForeignKeyNotValid
	OpValidateForeignKey
	OpDropForeignKey
	OpAddUnique
	OpDropUnique
)

type DdlOp struct {
	Kind DdlOpKind

	// AddColumn
	ColumnName string
	ColumnSpec ColumnSpec

	// RenameColumn
	RenameFrom string
	RenameTo   string

	// DropSyncTrigger
	SyncField string

	// BackfillColumn
	BackfillOpID        string
	BackfillColumn      string
	BackfillSourceField string
	BackfillSQLType     string

	// CreateIndexConcurrently / DropIndexConcurrently
	IndexName string
	IndexSpec IndexSpec

	// AddForeignKeyNotValid / ValidateForeignKey / DropForeignKey
	FkName string
	FkSpec FkSpec

	// AddUnique / DropUnique
	UniqueName string
	UniqueSpec UniqueSpec
}

// Cost governs whether the executor must set Migrating before running this op.
func (op DdlOp) Cost() Cost {
	switch op.Kind {
	case OpBackfillColumn:
		return CostHeavy
	case OpCreateIndexConcurrently, OpDropIndexConcurrently, OpValidateForeignKey:
		return CostBackgroundFast
	default:
		return CostInstant
	}
}

// ExecutionMode governs how the executor runs this op.
func (op DdlOp) ExecutionMode() ExecutionMode {
	switch op.Kind {
	case OpCreateIndexConcurrently, OpDropIndexConcurrently:
		return ModeNonTransactional
	case OpBackfillColumn:
		return ModeBatched
	default:
		return ModeTransactional
	}
}

// Diff is the list of operations that takes actual (nil: no table yet) to desired, in the order
// they have to run.
func Diff(desired PhysicalSchema, actual *PhysicalSchema, renames [][2]string) []DdlOp {
	d := &differ{desired: desired}
	d.start(actual)
	d.renames(renames)
	d.columns()
	d.indexes()
	d.foreignKeys()
	d.uniques()
	return topoSort(d.ops)
}

// differ builds the operations; actual is a copy it may change as renames are applied.
type differ struct {
	desired PhysicalSchema
	actual  PhysicalSchema
	ops     []DdlOp
}

func (d *differ) add(op DdlOp) { d.ops = append(d.ops, op) }

func (d *differ) start(actual *PhysicalSchema) {
	if actual != nil {
		d.actual = clonePhysicalSchema(*actual)
		return
	}
	d.add(DdlOp{Kind: OpCreateTable})
	d.actual = EmptySchema(d.desired.Table)
	// CREATE TABLE already holds the framework columns: adding them again is a no-op statement.
	for _, c := range frameworkColumns {
		if spec, ok := d.desired.Columns[c.name]; ok {
			d.actual.Columns[c.name] = spec
		}
	}
}

// renames apply to the copy of actual first, so every later step already sees the new names.
func (d *differ) renames(renames [][2]string) {
	for _, rn := range renames {
		from, to := rn[0], rn[1]
		if _, ok := d.actual.Columns[to]; ok {
			continue
		}
		spec, ok := d.actual.Columns[from]
		if !ok {
			continue
		}
		if _, ok := d.desired.Columns[to]; !ok {
			continue
		}
		delete(d.actual.Columns, from)
		d.actual.Columns[to] = spec
		d.add(DdlOp{
			Kind:       OpRenameColumn,
			RenameFrom: from,
			RenameTo:   to,
		})
	}
}

// columns adds what is missing and never drops. While the table still has the legacy data column
// (HasLegacyData), a native column is also filled from data, resumably; the old sync triggers are
// dropped last so a writer still on the old code keeps both copies in step until the migration
// finishes.
func (d *differ) columns() {
	for _, name := range sortedKeys(d.desired.Columns) {
		spec := d.desired.Columns[name]
		actualSpec, exists := d.actual.Columns[name]
		if !exists {
			d.add(DdlOp{
				Kind:       OpAddColumn,
				ColumnName: name,
				ColumnSpec: spec,
			})
		}
		if spec.Origin.Kind != OriginNative || !d.actual.HasLegacyData {
			continue
		}
		if !exists || !actualSpec.Origin.Backfilled {
			d.add(DdlOp{
				Kind:                OpBackfillColumn,
				BackfillOpID:        BackfillOpID(d.desired.Table, name),
				BackfillColumn:      name,
				BackfillSourceField: name,
				BackfillSQLType:     spec.SQLType,
			})
		}
	}
	for _, field := range d.actual.LegacySyncTriggers {
		d.add(DdlOp{
			Kind:      OpDropSyncTrigger,
			SyncField: field,
		})
	}
}

func (d *differ) indexes() {
	for _, name := range sortedKeys(d.desired.Indexes) {
		spec := d.desired.Indexes[name]
		actual, exists := d.actual.Indexes[name]
		if exists && actual.Valid && indexMatches(actual, spec) {
			continue
		}
		if exists {
			d.add(DdlOp{
				Kind:      OpDropIndexConcurrently,
				IndexName: name,
			})
		}
		d.add(DdlOp{
			Kind:      OpCreateIndexConcurrently,
			IndexName: name,
			IndexSpec: spec,
		})
	}
	for _, name := range sortedKeys(d.actual.Indexes) {
		// A UNIQUE/PRIMARY KEY constraint automatically owns a backing index under its own name
		// — pg_indexes sees it like any other index, but it isn't a separate object this diff
		// manages: Postgres won't let a plain DROP INDEX remove it while the constraint exists
		// (dropping the constraint via DropUnique already takes the index with it).
		_, wanted := d.desired.Indexes[name]
		_, backedByUnique := d.actual.Uniques[name]
		if !wanted && !backedByUnique {
			d.add(DdlOp{
				Kind:      OpDropIndexConcurrently,
				IndexName: name,
			})
		}
	}
}

// foreignKeys gives a new key both AddForeignKeyNotValid and ValidateForeignKey in this same pass;
// "only VALIDATE" is for the crash between the two, where the first already committed.
func (d *differ) foreignKeys() {
	for _, name := range sortedKeys(d.desired.ForeignKeys) {
		spec := d.desired.ForeignKeys[name]
		actual, exists := d.actual.ForeignKeys[name]
		if exists && fkMatches(actual, spec) {
			if !actual.Validated {
				d.add(DdlOp{
					Kind:   OpValidateForeignKey,
					FkName: name,
				})
			}
			continue
		}
		if exists {
			d.add(DdlOp{
				Kind:   OpDropForeignKey,
				FkName: name,
			})
		}
		d.add(DdlOp{
			Kind:   OpAddForeignKeyNotValid,
			FkName: name,
			FkSpec: spec,
		})
		d.add(DdlOp{
			Kind:   OpValidateForeignKey,
			FkName: name,
		})
	}
	for _, name := range sortedKeys(d.actual.ForeignKeys) {
		if _, wanted := d.desired.ForeignKeys[name]; !wanted {
			d.add(DdlOp{
				Kind:   OpDropForeignKey,
				FkName: name,
			})
		}
	}
}

// uniques handles the separately named constraint, not the unique indexes created above.
func (d *differ) uniques() {
	for _, name := range sortedKeys(d.desired.Uniques) {
		spec := d.desired.Uniques[name]
		actual, exists := d.actual.Uniques[name]
		if exists && stringSlicesEqual(actual.Columns, spec.Columns) {
			continue
		}
		if exists {
			d.add(DdlOp{
				Kind:       OpDropUnique,
				UniqueName: name,
			})
		}
		d.add(DdlOp{
			Kind:       OpAddUnique,
			UniqueName: name,
			UniqueSpec: spec,
		})
	}
	for _, name := range sortedKeys(d.actual.Uniques) {
		if _, wanted := d.desired.Uniques[name]; !wanted {
			d.add(DdlOp{
				Kind:       OpDropUnique,
				UniqueName: name,
			})
		}
	}
}

func indexMatches(actual, desired IndexSpec) bool {
	return NormalizeExpr(actual.Expression) == NormalizeExpr(desired.Expression) &&
		actual.Unique == desired.Unique &&
		actual.Using == desired.Using &&
		whereClauseMatches(actual.WhereClause, desired.WhereClause)
}

func whereClauseMatches(actual, desired string) bool {
	if actual == "" && desired == "" {
		return true
	}
	if actual == "" || desired == "" {
		return false
	}
	return NormalizeExpr(actual) == NormalizeExpr(desired)
}

func fkMatches(actual, desired FkSpec) bool {
	return actual.Column == desired.Column && actual.RefTable == desired.RefTable &&
		actual.RefColumn == desired.RefColumn &&
		actual.ScopeColumn == desired.ScopeColumn && actual.OnDelete == desired.OnDelete
}

// Every drop in the FK/unique/index family ranks strictly before every create/add in that family —
// not paired same-rank with its own create/add — because a same-*name* transition from a UNIQUE
// constraint to a plain index needs its DropUnique to run *before* any
// DropIndexConcurrently/CreateIndexConcurrently touching that name.
func topoSort(ops []DdlOp) []DdlOp {
	sort.SliceStable(ops, func(i, j int) bool { return opRank(ops[i]) < opRank(ops[j]) })
	return ops
}

// opRank is where an op runs relative to the others.
func opRank(op DdlOp) int {
	switch op.Kind {
	case OpCreateTable:
		return 0
	case OpRenameColumn:
		return 10
	case OpAddColumn:
		return 20
	case OpBackfillColumn:
		return 30
	case OpDropSyncTrigger:
		return 40
	case OpDropForeignKey:
		return 50
	case OpDropUnique:
		return 60
	case OpDropIndexConcurrently:
		return 70
	case OpCreateIndexConcurrently:
		return 80
	case OpAddUnique:
		return 90
	case OpAddForeignKeyNotValid:
		return 100
	case OpValidateForeignKey:
		return 110
	default:
		return 990
	}
}

// rankTypeChange is where a generated column type change runs: after the old indexes and
// constraints are gone, before the new ones are built.
const rankTypeChange = 75

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func clonePhysicalSchema(s PhysicalSchema) PhysicalSchema {
	out := EmptySchema(s.Table)
	out.HasLegacyData = s.HasLegacyData
	out.LegacySyncTriggers = append([]string(nil), s.LegacySyncTriggers...)
	for k, v := range s.Columns {
		out.Columns[k] = v
	}
	for k, v := range s.Indexes {
		out.Indexes[k] = v
	}
	for k, v := range s.ForeignKeys {
		out.ForeignKeys[k] = v
	}
	for k, v := range s.Uniques {
		cols := make([]string, len(v.Columns))
		copy(cols, v.Columns)
		out.Uniques[k] = UniqueSpec{Columns: cols}
	}
	return out
}

// TypeMismatch is a native column whose existing SQL type differs from what the EntityDefinition now
// asks for (a field's kind was changed). Diff never alters a column's type on its own: that rewrites
// the table and can fail on existing values, so it is the explicit widen_type migration's job.
type TypeMismatch struct {
	Column, Have, Want string
}

// ColumnTypeMismatches lists every native column that exists with a different type than desired.
func ColumnTypeMismatches(desired PhysicalSchema, actual *PhysicalSchema) []TypeMismatch {
	if actual == nil {
		return nil
	}
	var out []TypeMismatch
	for _, name := range sortedKeys(desired.Columns) {
		want := desired.Columns[name]
		have, ok := actual.Columns[name]
		if !ok || want.Origin.Kind != OriginNative {
			continue
		}
		if have.SQLType != want.SQLType {
			out = append(out, TypeMismatch{
				Column: name,
				Have:   have.SQLType,
				Want:   want.SQLType,
			})
		}
	}
	return out
}

// IsDestructive: the op removes a guarantee or an object rather than adding one (an FK, a unique
// constraint or a sync trigger goes away). Dropping an index only costs speed and is not counted.
// Nothing Diff emits ever drops a column or data.
func (op DdlOp) IsDestructive() bool {
	switch op.Kind {
	case OpDropForeignKey, OpDropUnique, OpDropSyncTrigger:
		return true
	default:
		return false
	}
}
