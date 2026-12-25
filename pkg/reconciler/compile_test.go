package reconciler

import (
	"fmt"
	"strings"
	"testing"

	"github.com/metap-org/metap/pkg/metadata"
	"github.com/stretchr/testify/require"
)

func plainField(name string, kind metadata.FieldKind) metadata.EntityField {
	return metadata.EntityField{
		Name:  name,
		Label: name,
		Kind:  kind,
	}
}

func testEntity(name string, fields []metadata.EntityField) metadata.EntityDefinition {
	return metadata.EntityDefinition{
		Name:      name,
		Label:     name,
		TableName: QualifiedTableNameFor(name),
		Fields:    fields,
		ListViews: []metadata.EntityListView{{Name: "default", Label: "Default", MaxLimit: 50}},
	}
}

func boolp(b bool) *bool    { return &b }
func strp(s string) *string { return &s }

func TestTableNameManglesDots(t *testing.T) {
	got := TableNameFor("hr.employees")
	require.Equal(t, "hr_employees", got, "got %q", got)
}

func TestQualifiedTableNameForDefaultsToEntitySchema(t *testing.T) {
	got := QualifiedTableNameFor("hr.employees")
	require.Equal(t, "entities.hr_employees", got, "got %q", got)
	require.Equal(
		t,
		QualifiedTableNameIn("hr.employees", EntitySchema),
		QualifiedTableNameFor("hr.employees"),
		"expected equal",
	)
}

func TestQualifiedTableNameInHonorsADifferentSchema(t *testing.T) {
	got := QualifiedTableNameIn("hr.employees", "t_acme")
	require.Equal(t, "t_acme.hr_employees", got, "got %q", got)
}

func TestFrameworkColumnsAlwaysPresent(t *testing.T) {
	schema, err := Compile(testEntity("hr.departments", nil))
	require.NoError(t, err)
	require.Equal(t, "entities.hr_departments", schema.Table, "got %q", schema.Table)
	for _, name := range FrameworkColumnNames() {
		_, ok := schema.Columns[name]
		require.True(t, ok, "missing framework column %s", name)
	}
}

func TestPlainFieldGetsAColumnButNoIndex(t *testing.T) {
	schema, err := Compile(
		testEntity("t.e", []metadata.EntityField{plainField("notes", metadata.KindString)}),
	)
	require.NoError(t, err)
	require.Len(t, schema.Columns, len(frameworkColumns)+1, "got %d columns", len(schema.Columns))
	if len(fieldIdx(schema)) != 0 {
		require.FailNow(t, fmt.Sprintf("expected no indexes, got %d", len(fieldIdx(schema))))
	}
}

func TestIndexedFieldGetsItsOwnColumnAndAColumnIndex(t *testing.T) {
	f := plainField("departmentId", metadata.KindString)
	f.Indexed = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	require.Len(t, schema.Columns, len(frameworkColumns)+1, "one native column per field")
	require.Equal(t, OriginNative, schema.Columns["departmentId"].Origin.Kind)
	require.NotContains(t, schema.Columns, "data", "there is no data jsonb column any more")
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("got %d indexes", len(fieldIdx(schema))))
	}
	for _, idx := range fieldIdx(schema) {
		require.Equal(t, `"departmentId"`, idx.Expression, "got %q", idx.Expression)
		require.False(t, idx.Unique, "expected not unique")
	}
}

func TestIndexedDateFieldIndexesTheTypedColumn(t *testing.T) {
	f := plainField("dueDate", metadata.KindDate)
	f.Indexed = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("got %d", len(fieldIdx(schema))))
	}
	for _, idx := range fieldIdx(schema) {
		require.Equal(t, `"dueDate"`, idx.Expression, "got %q", idx.Expression)
	}
}

func TestEveryKindGetsItsTypedColumn(t *testing.T) {
	f := plainField("amount", metadata.KindMoney)
	f.Indexed = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	col, ok := schema.Columns["amount"]
	require.True(t, ok, "real column expected")
	require.Equal(t, "numeric(18,4)", col.SQLType, "got %q", col.SQLType)
	require.Equal(t, OriginNative, col.Origin.Kind, "expected Native origin")
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("got %d", len(fieldIdx(schema))))
	}
}

func TestUniqueFieldGetsASinglePartialUniqueIndexNotABlanketConstraint(t *testing.T) {
	f := plainField("sku", metadata.KindString)
	f.Unique = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	require.Len(t, schema.Uniques, 0, "expected no blanket unique constraints")
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("got %d", len(fieldIdx(schema))))
	}
	for _, idx := range fieldIdx(schema) {
		require.True(t, idx.Unique, "expected unique")
		require.Equal(t, "deleted = false", idx.WhereClause, "got %q", idx.WhereClause)
	}
}

func TestReferenceFieldGetsFkRegardlessOfIndexedFlag(t *testing.T) {
	f := plainField("departmentId", metadata.KindReference)
	f.RefEntity = strp("hr.departments")
	schema, err := Compile(testEntity("hr.employees", []metadata.EntityField{f}))
	require.NoError(t, err)
	require.Len(t, schema.ForeignKeys, 1, "got %d", len(schema.ForeignKeys))
	for _, fk := range schema.ForeignKeys {
		require.Equal(t, "entities.hr_departments", fk.RefTable, "got %q", fk.RefTable)
		require.Equal(t, "id", fk.RefColumn, "got %q", fk.RefColumn)
	}
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("got %d", len(fieldIdx(schema))))
	}
	for _, idx := range fieldIdx(schema) {
		require.Equal(t, `"departmentId"`, idx.Expression, "got %q", idx.Expression)
	}
}

// RefersTo (a cross-service link, roadmap 116) is a plain string column: no FK to a table that
// lives in another service, and the same physical schema as before it was declared.
func TestRefersToFieldGetsNoForeignKey(t *testing.T) {
	plain := plainField("zoneId", metadata.KindString)
	linked := plainField("zoneId", metadata.KindString).RefersTo("waf.zones")
	before, err := Compile(testEntity("waf.scan_jobs", []metadata.EntityField{plain}))
	require.NoError(t, err)
	after, err := Compile(testEntity("waf.scan_jobs", []metadata.EntityField{linked}))
	require.NoError(t, err)
	require.Empty(t, after.ForeignKeys)
	require.Equal(t, before, after, "declaring the link changes nothing physical")
}

func TestSearchableFtsFieldGetsGinTsvectorExpressionIndex(t *testing.T) {
	f := plainField("description", metadata.KindString)
	f.Searchable = boolp(true)
	f.SearchMode = strp("fts")
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	for _, idx := range fieldIdx(schema) {
		require.Contains(t, idx.Expression, "to_tsvector", "got %q", idx.Expression)
		require.Equal(t, "gin", idx.Using, "got %q", idx.Using)
	}
}

func TestSearchableSubstringFieldGetsGinTrgmExpressionIndex(t *testing.T) {
	f := plainField("title", metadata.KindString)
	f.Searchable = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	for _, idx := range fieldIdx(schema) {
		require.Contains(t, idx.Expression, "gin_trgm_ops", "got %q", idx.Expression)
	}
}

func TestSearchableAndUniqueFieldGetsBothAGinIndexAndAPartialUniqueIndex(t *testing.T) {
	f := plainField("hostname", metadata.KindString)
	f.Searchable = boolp(true)
	f.Unique = boolp(true)
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	if len(fieldIdx(schema)) != 2 {
		require.FailNow(t, fmt.Sprintf("expected 2 indexes, got %d", len(fieldIdx(schema))))
	}
	var foundGin, foundUnique bool
	for _, idx := range fieldIdx(schema) {
		if strings.Contains(idx.Expression, "gin_trgm_ops") {
			foundGin = true
			require.False(t, idx.Unique, "trgm index must not be unique")
		}
		if idx.Unique {
			foundUnique = true
			require.Equal(t, "deleted = false", idx.WhereClause, "got %q", idx.WhereClause)
		}
	}
	require.True(t, foundGin, "expected both a trgm index and a unique index")
	require.True(t, foundUnique, "expected both a trgm index and a unique index")
}

func TestCompositeUniqueConstraintBuildsOnePartialUniqueIndexOverBothFields(t *testing.T) {
	e := testEntity(
		"t.e",
		[]metadata.EntityField{
			plainField("type", metadata.KindString),
			plainField("value", metadata.KindString),
		},
	)
	e.UniqueConstraints = []metadata.EntityUniqueConstraint{{Fields: []string{"type", "value"}}}
	schema, err := Compile(e)
	require.NoError(t, err)
	if len(fieldIdx(schema)) != 1 {
		require.FailNow(t, fmt.Sprintf("expected exactly 1 index, got %d", len(fieldIdx(schema))))
	}
	for _, idx := range fieldIdx(schema) {
		require.True(t, idx.Unique, "expected unique")
		require.Equal(t, "deleted = false", idx.WhereClause, "got %q", idx.WhereClause)
		require.Contains(t, idx.Expression, `"type"`, "got %q", idx.Expression)
		require.Contains(t, idx.Expression, `"value"`, "got %q", idx.Expression)
	}
}

func TestCompositeUniqueIndexNameIsDeterministicallyTruncatedWhenTooLong(t *testing.T) {
	fields := []string{strings.Repeat("a", 30), strings.Repeat("b", 30), strings.Repeat("c", 30)}
	name := compositeUniqueIndexName("t.e", fields)
	require.False(t, len(name) > 63, "got length %d", len(name))
	require.Equal(t, compositeUniqueIndexName("t.e", fields), name, "expected stable across calls")
}

func TestFieldNameCollidingWithAFrameworkColumnIsRejected(t *testing.T) {
	_, err := Compile(
		testEntity("t.e", []metadata.EntityField{plainField("version", metadata.KindString)}),
	)
	require.Error(t, err, "got %v", err)
	require.Contains(t, err.Error(), "version", "got %v", err)
}

func TestNoFrameworkColumnIsNamedTenantID(t *testing.T) {
	require.NotContains(t, FrameworkColumnNames(), "tenant_id")
}

func TestShortEntityNamePassesTheTableNameLengthGuard(t *testing.T) {
	require.NoError(t, CheckTableNameLength("hr.employees"))
}

func TestEntityNameManglingToOver63BytesIsRejectedNotSilentlyTruncated(t *testing.T) {
	longName := "test." + strings.Repeat("a", 70)
	err := CheckTableNameLength(longName)
	require.Error(t, err, "got %v", err)
	require.Contains(t, err.Error(), "63-byte", "got %v", err)
}

func TestCompileRejectsAnEntityWhoseTableNameWouldBeTooLong(t *testing.T) {
	longName := "test." + strings.Repeat("a", 70)
	_, err := Compile(testEntity(longName, nil))
	require.Error(t, err, "got %v", err)
	require.Contains(t, err.Error(), "63-byte", "got %v", err)
}

// fieldIdx is the schema's indexes. Before roadmap 128 it dropped the tenant_id index every table
// got; no table gets one now, and TestNoIndexLeadsWithOrIsOnTenantID holds that.
func fieldIdx(schema PhysicalSchema) map[string]IndexSpec { return schema.Indexes }

func TestNoIndexLeadsWithOrIsOnTenantID(t *testing.T) {
	slug := plainField("slug", metadata.KindString)
	slug.Unique = boolp(true)
	dept := plainField("departmentId", metadata.KindString)
	dept.Indexed = boolp(true)
	e := testEntity(
		"t.e",
		[]metadata.EntityField{
			slug,
			dept,
			plainField("type", metadata.KindString),
			plainField("value", metadata.KindString),
		},
	)
	e.UniqueConstraints = []metadata.EntityUniqueConstraint{{Fields: []string{"type", "value"}}}
	schema, err := Compile(e)
	require.NoError(t, err)
	require.NotEmpty(t, schema.Indexes)
	for name, idx := range schema.Indexes {
		require.NotContains(t, idx.Expression, "tenant_id", "index %s", name)
	}
	require.Equal(t, `"slug"`, schema.Indexes[indexName("t.e", "slug", "uniq")].Expression)
	require.Equal(
		t,
		`"type", "value"`,
		schema.Indexes[compositeUniqueIndexName("t.e", []string{"type", "value"})].Expression,
	)
}

func TestNonUniqueFkColumnKeepsSingleColumnIndex(t *testing.T) {
	f := plainField("projectId", metadata.KindReference)
	ref := "t.p"
	f.RefEntity = &ref
	schema, err := Compile(testEntity("t.e", []metadata.EntityField{f}))
	require.NoError(t, err)
	got := schema.Indexes[indexName("t.e", "projectId", "idx")].Expression
	require.Equal(t, `"projectId"`, got, "got %q", got)
}

func TestADeclaredIndexTakesThePlaceOfItsFirstFieldsOwn(t *testing.T) {
	shop, state := plainField("shop", metadata.KindString), plainField("state", metadata.KindString)
	shop.Indexed, state.Indexed = boolp(true), boolp(true)
	e := testEntity("t.e", []metadata.EntityField{shop, state})
	e.Indexes = []metadata.EntityIndex{
		{Fields: []string{"shop", "-createdAt"}},
		{Fields: []string{"-updatedAt"}},
	}

	schema, err := Compile(e)
	require.NoError(t, err)
	require.Equal(t, map[string]IndexSpec{
		"idx_t_e_shop_createdAt": {Expression: `"shop", created_at DESC, id`, Valid: true},
		"idx_t_e_updatedAt":      {Expression: `updated_at DESC, id`, Valid: true},
		"idx_t_e_state":          {Expression: `"state"`, Valid: true},
	}, fieldIdx(schema))
}
