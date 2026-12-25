// Compile(desired) -> PhysicalSchema — the desired-state half of the reconcile pipeline. A pure
// function: same EntityDefinition always compiles to the same PhysicalSchema, no I/O.
package reconciler

import (
	"fmt"
	"strings"

	"github.com/metap-org/metap/pkg/metadata"
)

// FrameworkColumn is one of the fixed columns every per-entity table has, independent of
// EntityFields.
type frameworkColumn struct {
	name     string
	sqlType  string
	nullable bool
}

var frameworkColumns = []frameworkColumn{
	{"id", "uuid", false},
	{"code", "varchar(120)", true},
	{"status", "varchar(80)", true},
	{"version", "integer", false},
	{"deleted", "boolean", false},
	{"created_at", "timestamptz", false},
	{"updated_at", "timestamptz", false},
	{"created_by", "uuid", true},
	{"updated_by", "uuid", true},
}

// legacyDataColumn is the pre-Phase-106 payload column. It is no longer part of any desired
// schema; Introspect still recognises it on a table that has not been migrated yet.
const legacyDataColumn = "data"

// FrameworkColumnNames returns every framework column's name, in declaration order.
func FrameworkColumnNames() []string {
	names := make([]string, len(frameworkColumns))
	for i, c := range frameworkColumns {
		names[i] = c.name
	}
	return names
}

// EntitySchema: every table-per-entity table lives in this schema, never "public" — public is
// where the shared users/policies/... framework tables live.
const EntitySchema = "entities"

// TableNameFor mangles an EntityDefinition.Name's dotted namespace ("hr.employees") into a bare
// SQL identifier ("hr_employees") — used for index/trigger/function naming, where a schema
// prefix would just be noise.
func TableNameFor(entityName string) string {
	return strings.ReplaceAll(entityName, ".", "_")
}

// QualifiedTableNameFor is the actual physical table identifier EntitySchema + TableNameFor's
// mangled name uses, e.g. "entities.jira_issues".
func QualifiedTableNameFor(entityName string) string {
	return QualifiedTableNameIn(entityName, EntitySchema)
}

// QualifiedTableNameIn is the same as QualifiedTableNameFor, but for a caller that already knows
// which schema it wants instead of always taking the one shared EntitySchema.
func QualifiedTableNameIn(entityName, schema string) string {
	return schema + "." + TableNameFor(entityName)
}

// schemaOf is the schema a table_name names ("waf.zones" -> "waf"), or "" for a bare one, which
// lives in the connection's current schema (so one set of definitions serves a schema per tenant).
func schemaOf(tableName string) string {
	schema, _, ok := strings.Cut(tableName, ".")
	if !ok {
		return ""
	}
	return schema
}

// siblingTable is the table_name of another entity beside tableName: qualified the same way.
func siblingTable(tableName, entityName string) string {
	if schema := schemaOf(tableName); schema != "" {
		return QualifiedTableNameIn(entityName, schema)
	}
	return TableNameFor(entityName)
}

// CheckTableNameLength rejects an entity name whose mangled table name would exceed Postgres's
// 63-byte identifier limit — Postgres silently truncates rather than erroring, which could let
// two entity names collide on one physical table with no warning.
func CheckTableNameLength(entityName string) error {
	mangled := TableNameFor(entityName)
	if len(mangled) > 63 {
		return fmt.Errorf(
			"entity name '%s' mangles to a %d-byte table name ('%s'), over Postgres's 63-byte identifier limit — choose a shorter entity name",
			entityName,
			len(mangled),
			mangled,
		)
	}
	return nil
}

func indexName(entityName, fieldName, kind string) string {
	return kind + "_" + TableNameFor(entityName) + "_" + fieldName
}

func fnv1a(data []byte) uint32 {
	var hash uint32 = 0x811c9dc5
	for _, b := range data {
		hash ^= uint32(b)
		hash *= 0x01000193
	}
	return hash
}

// compositeUniqueIndexName is the deterministic name for a composite UniqueConstraints entry —
// the same uniq_<table>_<field> shape a single Unique:true field gets, extended to join every
// field in the group with "_". Truncates deterministically with a short hash suffix rather than
// rejecting the entity outright when the name would exceed 63 bytes.
func compositeUniqueIndexName(entityName string, fields []string) string {
	return compositeIndexName("uniq", entityName, fields)
}

func compositeIndexName(kind, entityName string, fields []string) string {
	full := kind + "_" + TableNameFor(entityName) + "_" + strings.Join(fields, "_")
	if len(full) <= 63 {
		return full
	}
	suffix := fmt.Sprintf("_%08x", fnv1a([]byte(full)))
	keep := 63 - len(suffix)
	end := keep
	if end > len(full) {
		end = len(full)
	}
	for end > 0 && !utf8RuneBoundary(full, end) {
		end--
	}
	return full[:end] + suffix
}

// utf8RuneBoundary reports whether byte index i in s falls on a UTF-8 rune boundary.
func utf8RuneBoundary(s string, i int) bool {
	if i == 0 || i == len(s) {
		return true
	}
	// A continuation byte has its top two bits set to 10 — not a boundary.
	return s[i]&0xC0 != 0x80
}

// fieldIndexExpression is the expression a field contributes to an index — its own column,
// whether it is that field's single-field index or one of several fields inside a composite
// UniqueConstraints entry.
func fieldIndexExpression(field metadata.EntityField) string {
	return fmt.Sprintf(`"%s"`, field.Name)
}

// Compile compiles an EntityDefinition into its target PhysicalSchema under table-per-entity.
//
//   - Every field (except code/status, which are framework columns) gets its own typed,
//     nullable column; there is no data jsonb payload (Phase 106).
//   - Every Reference field with a RefEntity gets a real FK (referential integrity).
//   - Indexed/Sortable/Unique fields get a btree index on the column (Unique: a partial unique
//     index WHERE deleted = false); Searchable string/enum fields a GIN index (tsvector for
//     SearchMode=="fts", trigram otherwise).
func Compile(entity metadata.EntityDefinition) (PhysicalSchema, error) {
	if err := CheckTableNameLength(entity.Name); err != nil {
		return PhysicalSchema{}, err
	}
	// Uses entity.TableName as-is, not a freshly recomputed QualifiedTableNameFor(entity.Name) —
	// a caller may have called QualifiedTableNameIn with a different schema, and compile() must
	// manage DDL against the *actual* table CrudService reads/writes, not a recomputed guess.
	schema := EmptySchema(entity.TableName)

	frameworkNames := map[string]bool{}
	for _, c := range frameworkColumns {
		frameworkNames[c.name] = true
		schema.Columns[c.name] = ColumnSpec{
			SQLType:  c.sqlType,
			Nullable: c.nullable,
			Origin:   ColumnOrigin{Kind: OriginFramework},
		}
	}

	for _, field := range entity.Fields {
		// "code"/"status" are the two framework columns an EntityField is *expected* to
		// name-collide with — CrudService already mirrors a code-holding or workflow-state
		// field's value into these directly, independent of this compiler's own machinery.
		if field.Name == "code" || field.Name == "status" {
			continue
		}
		if frameworkNames[field.Name] || field.Name == legacyDataColumn {
			return PhysicalSchema{}, fmt.Errorf(
				"entity '%s' field '%s' collides with a framework column name",
				entity.Name,
				field.Name,
			)
		}
		if err := compileField(&schema, entity, field); err != nil {
			return PhysicalSchema{}, err
		}
	}
	compileUniqueConstraints(&schema, entity)
	compileIndexes(&schema, entity)
	for _, scope := range entity.Scopes {
		if scope.Key {
			// A foreign key needs a whole unique constraint to point at, a partial index will not do.
			columns := []string{scope.Field, "id"}
			schema.Uniques[compositeUniqueIndexName(entity.Name, columns)] = UniqueSpec{
				Columns: columns,
			}
		}
	}
	return schema, nil
}

// compileField gives a field its column, its indexes and, for a reference, its foreign key.
func compileField(
	schema *PhysicalSchema,
	entity metadata.EntityDefinition,
	field metadata.EntityField,
) error {
	// Every field has its own typed, nullable column (Phase 106). Nullable on purpose: a
	// NOT NULL column cannot be added to a table that already has rows without a default,
	// and CrudService's payload validation is the required-field gate.
	schema.Columns[field.Name] = ColumnSpec{
		SQLType:  metadata.FieldKindSQLType(field.Kind),
		Nullable: true,
		Origin: ColumnOrigin{
			Kind:       OriginNative,
			Backfilled: true,
		},
	}
	// A field can be both searchable and unique (waf.zones.hostname), so both apply.
	if boolVal(field.Searchable) {
		if err := compileSearchIndex(schema, entity, field); err != nil {
			return err
		}
	}

	col := fieldIndexExpression(field)
	unique := boolVal(field.Unique)
	isFkReference := field.Kind == metadata.KindReference && field.RefEntity != nil
	if unique || boolVal(field.Indexed) || boolVal(field.Sortable) || isFkReference {
		kind := "idx"
		// An index covers the column alone: a database holds one tenant's data (roadmap 128), so
		// no index leads with tenant_id and "unique" means unique in the database.
		idx := IndexSpec{
			Expression: col,
			Unique:     unique,
			Valid:      true,
		}
		// A Unique field gets a *partial* unique index (WHERE deleted = false), never a
		// blanket table UNIQUE constraint.
		if unique {
			kind = "uniq"
			idx.WhereClause = "deleted = false"
		}
		schema.Indexes[indexName(entity.Name, field.Name, kind)] = idx
	}
	if isFkReference {
		spec := FkSpec{
			Column: field.Name,
			// Assumes the referenced entity lives in this *same* schema as the entity being
			// compiled — true for every Reference in this codebase today.
			RefTable:  siblingTable(entity.TableName, *field.RefEntity),
			RefColumn: "id",
			OnDelete:  OnDeleteRestrict,
			Validated: true,
		}
		if field.RefScope != nil {
			scope, ok := metadata.ScopeField(entity, *field.RefScope)
			if !ok {
				return fmt.Errorf(
					"entity '%s' field '%s' is limited to scope %q, which the entity does not declare",
					entity.Name,
					field.Name,
					*field.RefScope,
				)
			}
			spec.ScopeColumn = scope.Name
		}
		schema.ForeignKeys[fmt.Sprintf("fk_%s_%s", TableNameFor(entity.Name), field.Name)] = spec
	}
	return nil
}

// compileSearchIndex is a GIN index straight over the column. Trigram and tsvector both operate on
// text, so a searchable field must be a string-like kind.
func compileSearchIndex(
	schema *PhysicalSchema,
	entity metadata.EntityDefinition,
	field metadata.EntityField,
) error {
	if field.Kind != metadata.KindString && field.Kind != metadata.KindEnum {
		return fmt.Errorf(
			"entity '%s' field '%s' is searchable but its kind is not string or enum",
			entity.Name,
			field.Name,
		)
	}
	col := fieldIndexExpression(field)
	kind, expr := "trgm", fmt.Sprintf("%s gin_trgm_ops", col)
	if field.SearchMode != nil && *field.SearchMode == "fts" {
		kind, expr = "gin", fmt.Sprintf("to_tsvector('simple', %s)", col)
	}
	schema.Indexes[indexName(entity.Name, field.Name, kind)] = IndexSpec{
		Expression: expr,
		Using:      "gin",
		Valid:      true,
	}
	return nil
}

// compileUniqueConstraints gives each composite constraint the same partial index shape a
// single unique field gets, over all of its fields' expressions joined.
func compileUniqueConstraints(schema *PhysicalSchema, entity metadata.EntityDefinition) {
	fieldByName := map[string]metadata.EntityField{}
	for _, f := range entity.Fields {
		fieldByName[f.Name] = f
	}
	for _, constraint := range entity.UniqueConstraints {
		exprs := make([]string, len(constraint.Fields))
		for i, name := range constraint.Fields {
			exprs[i] = fieldIndexExpression(fieldByName[name])
		}
		schema.Indexes[compositeUniqueIndexName(entity.Name, constraint.Fields)] = IndexSpec{
			Expression:  strings.Join(exprs, ", "),
			Unique:      true,
			Valid:       true,
			WhereClause: "deleted = false",
		}
	}
}

// compileIndexes gives each EntityIndex a btree over its columns and the record id: what a list
// orders by, so that a page is read from the index and never sorted. It is not partial: with
// "deleted" as a bind parameter Postgres could not use it in a generic plan. Postgres's default place
// of NULLs (last ascending, first descending) is the one that lists ask for.
func compileIndexes(schema *PhysicalSchema, entity metadata.EntityDefinition) {
	for _, index := range entity.Indexes {
		names := make([]string, len(index.Fields))
		columns := make([]string, 0, len(index.Fields)+1)
		for i, entry := range index.Fields {
			name, descending := metadata.IndexField(entry)
			names[i] = name
			column := indexColumn(name)
			if descending {
				column += " DESC"
			}
			columns = append(columns, column)
		}
		columns = append(columns, "id")
		// Whatever the first field's own index answers, this one answers too.
		delete(schema.Indexes, indexName(entity.Name, names[0], "idx"))
		schema.Indexes[compositeIndexName("idx", entity.Name, names)] = IndexSpec{
			Expression: strings.Join(columns, ", "),
			Valid:      true,
		}
	}
}

func indexColumn(name string) string {
	switch name {
	case "createdAt":
		return "created_at"
	case "updatedAt":
		return "updated_at"
	default:
		return fmt.Sprintf(`"%s"`, name)
	}
}

func boolVal(p *bool) bool { return p != nil && *p }
