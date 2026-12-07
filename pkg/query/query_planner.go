// QueryPlanner — the actual Postgres-dialect seam in this codebase (jsonb_extract_path_text,
// keyset pagination, FTS).
package query

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

// msgCursorMismatch refuses a cursor made for another ordering.
const msgCursorMismatch = "Cursor does not match the current sort"

type InvalidCursorError struct{ Message string }

func (e *InvalidCursorError) Error() string { return e.Message }

// UnknownListViewError: ?listView=<name> requested a list view that doesn't exist on this
// entity.
type UnknownListViewError struct{ Name string }

func (e *UnknownListViewError) Error() string { return "Unknown list view: " + e.Name }

// UnknownFilterError: a filter names a field the list view does not declare as a filter. It is
// refused, never dropped: a dropped filter widens the answer to records nobody asked for.
type UnknownFilterError struct{ Field string }

func (e *UnknownFilterError) Error() string { return "Not a filter of this list: " + e.Field }

type ResolvedSort struct {
	Field      string
	Descending bool
}

// Filters is a slice of (field, value) pairs, not a map — deterministic iteration order matters
// here (the generated $N numbering must be reproducible for the same input).
type ListInput struct {
	Limit    int64
	Sort     *string
	Filters  [][2]string
	Cursor   *string
	ListView *string
	JQL      *string
	// Offset selects a numbered page (rows to skip) instead of a keyset Cursor; the two are
	// mutually exclusive. Offset is bounded by MaxListOffset.
	Offset int64
	// Search is a free-text term matched against every searchable string/enum field of the
	// entity (any field matching is enough). It is ANDed with Filters and JQL.
	Search *string
	// WithTotal asks List to also count the rows matching the filters (not just this page).
	WithTotal bool
}

// MaxListOffset bounds Offset: a deep OFFSET scans and discards every skipped row, so numbered
// paging past it should use a keyset cursor instead.
const MaxListOffset = 100000

// InvalidOffsetError: Offset negative or beyond MaxListOffset, or combined with a Cursor.
type InvalidOffsetError struct{ Message string }

func (e *InvalidOffsetError) Error() string { return e.Message }

// SearchNotSupportedError: Search was requested for an entity that declares no searchable
// string/enum field, so there is nothing to match against.
type SearchNotSupportedError struct{ Entity string }

func (e *SearchNotSupportedError) Error() string {
	return "Entity " + e.Entity + " has no searchable field"
}

type PlannedListQuery struct {
	WhereSQL     string
	OrderBySQL   string
	Params       []BindValue
	Limit        int64
	Offset       int64
	ResolvedSort ResolvedSort
	// CountWhereSQL is WhereSQL without the keyset-cursor condition; valid with the same Params
	// as long as the query has no Cursor (a count of "everything after the cursor" is not what a
	// caller means by a total).
	CountWhereSQL string
}

func parseSort(candidate *string, sortableFields map[string]bool) *ResolvedSort {
	if candidate == nil {
		return nil
	}
	descending := strings.HasPrefix(*candidate, "-")
	field := strings.TrimPrefix(*candidate, "-")
	if sortableFields[field] {
		return &ResolvedSort{
			Field:      field,
			Descending: descending,
		}
	}
	return nil
}

type sortColType int

const (
	sortColTimestamptz sortColType = iota
	sortColUUID
	sortColText
	sortColNumber
	sortColMoney
	sortColBool
	sortColDate
	sortColJSON
)

func (t sortColType) castSuffix() string {
	switch t {
	case sortColTimestamptz:
		return "::timestamptz"
	case sortColUUID:
		return "::uuid"
	case sortColNumber:
		return "::double precision"
	case sortColMoney:
		return "::numeric"
	case sortColBool:
		return "::boolean"
	case sortColDate:
		return "::date"
	case sortColJSON:
		return "::jsonb"
	default:
		return ""
	}
}

// sortColForKind maps a field's kind to the type of its column, so a value bound as text (a
// filter, a cursor) is cast to what the column actually is. Every field has its own typed
// column (Phase 106); text kinds need no cast.
func sortColForKind(kind metadata.FieldKind) sortColType {
	switch kind {
	case metadata.KindNumber:
		return sortColNumber
	case metadata.KindMoney:
		return sortColMoney
	case metadata.KindBoolean:
		return sortColBool
	case metadata.KindDate:
		return sortColDate
	case metadata.KindDatetime:
		return sortColTimestamptz
	case metadata.KindReference, metadata.KindID:
		return sortColUUID
	case metadata.KindJSON:
		return sortColJSON
	default:
		return sortColText
	}
}

// sortFieldExpression resolves a field name to the column expression holding its value and the
// type that column has. A name that is not a declared field resolves to a NULL literal: every
// comparison against it is false, which is what filtering on a key no record has always meant.
func sortFieldExpression(
	fieldName string,
	fieldDef *metadata.EntityField,
	params *ParamBuilder,
) (string, sortColType) {
	switch fieldName {
	case "createdAt":
		return "created_at", sortColTimestamptz
	case "updatedAt":
		return "updated_at", sortColTimestamptz
	}
	if fieldDef != nil {
		return `"` + fieldDef.Name + `"`, sortColForKind(fieldDef.Kind)
	}
	return "NULL::text", sortColText
}

func bindCursorValue(ct sortColType, value string, params *ParamBuilder) string {
	return params.Push(TextBind(value)) + ct.castSuffix()
}

// cursorCondition builds the keyset-pagination predicate for "every row strictly after the
// cursor's position", correctly accounting for Postgres's own NULL-ordering defaults (NULLS
// LAST for ASC, NULLS FIRST for DESC) instead of assuming every sort value is comparable with
// plain >/</=, which silently drops every row once a NULL sort value is involved, since SQL's
// three-valued logic makes NULL > x/NULL = x "unknown", never true, for any x.
//
// Under that NULL-ordering convention, a NULL sort value behaves as if it were the "largest"
// possible value in both directions — last under ASC, first under DESC. Four cases:
//   - ASC, cursor value real (v): next rows are sort_expr > v, the tiebreak on equal v, OR any
//     NULL row (the trailing NULL block always comes after every real value).
//   - DESC, cursor value real (v): next rows are only smaller reals — the leading NULL block (if
//     any) already sorted before v, already fully consumed by earlier pages.
//   - ASC, cursor value NULL: already inside the trailing NULL block, which is last — nothing but
//     more NULLs (tiebreak on id) can follow.
//   - DESC, cursor value NULL: still inside the leading NULL block — next rows are either more
//     NULLs (tiebreak on id) or, once that block ends, every real value.
func cursorCondition(sortExpr string, descending bool, valuePh *string, idPh string) string {
	switch {
	case !descending && valuePh != nil:
		return fmt.Sprintf(
			"((%s > %s) OR (%s = %s AND id > %s) OR %s IS NULL)",
			sortExpr,
			*valuePh,
			sortExpr,
			*valuePh,
			idPh,
			sortExpr,
		)
	case descending && valuePh != nil:
		return fmt.Sprintf(
			"((%s < %s) OR (%s = %s AND id > %s))",
			sortExpr,
			*valuePh,
			sortExpr,
			*valuePh,
			idPh,
		)
	case !descending:
		return fmt.Sprintf("(%s IS NULL AND id > %s)", sortExpr, idPh)
	default:
		return fmt.Sprintf("((%s IS NULL AND id > %s) OR %s IS NOT NULL)", sortExpr, idPh, sortExpr)
	}
}

// TenantScoper resolves the tenant a request is scoped to — the one thing the planners need
// from *permission.PermissionService.
type TenantScoper interface {
	ScopedTenant(rc *permission.RequestContext) (uuid.UUID, error)
}

func PlanList(
	metadataRegistry *metadata.MetadataRegistry,
	permissions TenantScoper,
	entityName string,
	input ListInput,
	context *permission.RequestContext,
	recordReadPolicies []permission.PolicyRow,
	opts ...PlanOption,
) (*PlannedListQuery, error) {
	entity, ok := metadataRegistry.GetEntity(entityName)
	if !ok {
		return nil, fmt.Errorf("Entity not found: %s", entityName)
	}

	// A database holds one tenant, so the scope adds no predicate; the call still rejects a caller with no valid tenant.
	if _, err := permissions.ScopedTenant(context); err != nil {
		return nil, err
	}

	listView, err := selectListView(entity, input.ListView)
	if err != nil {
		return nil, err
	}
	limit, err := pageLimit(input, listView)
	if err != nil {
		return nil, err
	}

	params := NewParamBuilder()
	params.SetEntity(entity)
	conditions, err := visibleConditions(entity, recordReadPolicies, context, params, opts)
	if err != nil {
		return nil, err
	}

	fields := fieldsByName(entity)
	filters, err := listFilters(listView, fields, input.Filters, params)
	if err != nil {
		return nil, err
	}
	conditions = append(conditions, filters...)

	if input.Search != nil && strings.TrimSpace(*input.Search) != "" {
		cond, ok := searchCondition(entity, strings.TrimSpace(*input.Search), params)
		if !ok {
			return nil, &SearchNotSupportedError{Entity: entity.Name}
		}
		conditions = append(conditions, cond)
	}

	// JQL's own ORDER BY (already validated sortable) takes priority over the plain ?sort= param
	// when both are present.
	requestedSort := input.Sort
	if input.JQL != nil {
		where, hasWhere, orderField, orderDesc, hasOrder, err := ParseAndCompileJQL(
			*input.JQL,
			entity,
			params,
		)
		if err != nil {
			return nil, err
		}
		if hasWhere {
			conditions = append(conditions, where)
		}
		if hasOrder {
			if orderDesc {
				orderField = "-" + orderField
			}
			requestedSort = &orderField
		}
	}

	resolvedSort := resolveSort(entity, listView, requestedSort)
	sortExpr, sortColT := sortFieldExpression(
		resolvedSort.Field,
		fields[resolvedSort.Field],
		params,
	)

	countWhereSQL := strings.Join(conditions, " AND ")

	if input.Cursor != nil {
		after, err := afterCursor(*input.Cursor, resolvedSort, sortExpr, sortColT, params)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, after)
	}

	direction := "ASC"
	nulls := "NULLS LAST"
	if resolvedSort.Descending {
		direction = "DESC"
		nulls = "NULLS FIRST"
	}
	orderBySQL := fmt.Sprintf("%s %s %s, id ASC", sortExpr, direction, nulls)

	return &PlannedListQuery{
		WhereSQL:      strings.Join(conditions, " AND "),
		OrderBySQL:    orderBySQL,
		Params:        params.Params,
		Limit:         limit,
		Offset:        input.Offset,
		ResolvedSort:  resolvedSort,
		CountWhereSQL: countWhereSQL,
	}, nil
}

// selectListView is the named view, or the entity's first one when none is named.
func selectListView(
	entity metadata.EntityDefinition,
	name *string,
) (*metadata.EntityListView, error) {
	if name == nil {
		if len(entity.ListViews) == 0 {
			return nil, nil
		}
		return &entity.ListViews[0], nil
	}
	for i := range entity.ListViews {
		if entity.ListViews[i].Name == *name {
			return &entity.ListViews[i], nil
		}
	}
	return nil, &UnknownListViewError{Name: *name}
}

// pageLimit caps the limit at the view's maximum and checks the offset.
func pageLimit(input ListInput, view *metadata.EntityListView) (int64, error) {
	maxLimit := int64(100)
	if view != nil {
		maxLimit = int64(view.MaxLimit)
	}
	if input.Offset < 0 || input.Offset > MaxListOffset {
		return 0, &InvalidOffsetError{
			Message: fmt.Sprintf("`offset` must be between 0 and %d.", MaxListOffset),
		}
	}
	if input.Offset > 0 && input.Cursor != nil {
		return 0, &InvalidOffsetError{Message: "`offset` and `cursor` cannot be combined."}
	}
	return min(input.Limit, maxLimit), nil
}

// visibleConditions is what every read starts from: not deleted, and visible to this caller.
func visibleConditions(
	entity metadata.EntityDefinition,
	policies []permission.PolicyRow,
	context *permission.RequestContext,
	params *ParamBuilder,
	opts []PlanOption,
) ([]string, error) {
	conditions := []string{"deleted = false"}
	clause, restricted, err := recordVisibility(entity, policies, context, params, opts)
	if err != nil {
		return nil, err
	}
	if restricted {
		conditions = append(conditions, clause)
	}
	return conditions, nil
}

func fieldsByName(entity metadata.EntityDefinition) map[string]*metadata.EntityField {
	out := map[string]*metadata.EntityField{}
	for i := range entity.Fields {
		out[entity.Fields[i].Name] = &entity.Fields[i]
	}
	return out
}

// listFilters compiles the ?field=value filters the list view allows.
func listFilters(
	view *metadata.EntityListView,
	fields map[string]*metadata.EntityField,
	filters [][2]string,
	params *ParamBuilder,
) ([]string, error) {
	allowed := map[string]bool{}
	if view != nil {
		for _, f := range view.Filters {
			allowed[f] = true
		}
	}
	var out []string
	for _, kv := range filters {
		field, value := kv[0], kv[1]
		if !allowed[field] {
			return nil, &UnknownFilterError{Field: field}
		}
		out = append(out, listFilter(field, fields[field], value, params))
	}
	return out, nil
}

func listFilter(
	field string,
	def *metadata.EntityField,
	value string,
	params *ParamBuilder,
) string {
	expr, colT := sortFieldExpression(field, def, params)
	searchable := def != nil && boolOrFalse(def.Searchable)

	switch {
	case searchable && def.SearchMode != nil && *def.SearchMode == "fts":
		ph := params.Push(TextBind(value))
		return "to_tsvector('simple', " + expr + ") @@ plainto_tsquery('simple', " + ph + ")"
	case searchable:
		return expr + " ILIKE " + params.Push(TextBind(ilikeEscape(value)))
	case value == "":
		// ?field= (empty value) means "field is unset" — the common REST convention. Binding
		// "" as $n::uuid (or any other typed cast) fails outright at the DB with "invalid
		// input syntax". field_expr IS NULL is correct for both storage shapes.
		return expr + " IS NULL"
	default:
		return expr + " = " + params.Push(TextBind(value)) + colT.castSuffix()
	}
}

// resolveSort is the requested sort if the field is sortable, else the view's, else newest first.
func resolveSort(
	entity metadata.EntityDefinition,
	view *metadata.EntityListView,
	requested *string,
) ResolvedSort {
	sortable := map[string]bool{"createdAt": true, "updatedAt": true}
	for _, f := range entity.Fields {
		if boolOrFalse(f.Sortable) {
			sortable[f.Name] = true
		}
	}
	if sort := parseSort(requested, sortable); sort != nil {
		return *sort
	}
	if view != nil {
		if sort := parseSort(view.DefaultSort, sortable); sort != nil {
			return *sort
		}
	}
	return ResolvedSort{
		Field:      "createdAt",
		Descending: true,
	}
}

// afterCursor is "rows after the cursor"; the cursor must have been made for this ordering.
func afterCursor(
	raw string,
	sort ResolvedSort,
	sortExpr string,
	sortColT sortColType,
	params *ParamBuilder,
) (string, error) {
	mismatch := &InvalidCursorError{Message: msgCursorMismatch}
	cursor, ok := DecodeCursor(raw)
	if !ok {
		return "", mismatch
	}
	wantDir := SortAsc
	if sort.Descending {
		wantDir = SortDesc
	}
	if cursor.Field != sort.Field || cursor.Dir != wantDir {
		return "", mismatch
	}
	cursorID, err := uuid.Parse(cursor.ID)
	if err != nil {
		return "", mismatch
	}
	var valuePh *string
	if cursor.Value != nil {
		ph := bindCursorValue(sortColT, *cursor.Value, params)
		valuePh = &ph
	}
	idPh := params.Push(UUIDBind(cursorID))
	return cursorCondition(sortExpr, sort.Descending, valuePh, idPh), nil
}

// searchCondition ORs a match on every searchable string/enum field: ILIKE substring, or the
// tsvector match for a field declared with fts search mode. ok=false when no field qualifies.
func searchCondition(
	entity metadata.EntityDefinition,
	term string,
	params *ParamBuilder,
) (string, bool) {
	var parts []string
	var likePh, ftsPh string
	for i := range entity.Fields {
		f := &entity.Fields[i]
		if !boolOrFalse(f.Searchable) ||
			(f.Kind != metadata.KindString && f.Kind != metadata.KindEnum) {
			continue
		}
		expr := `"` + f.Name + `"`
		if f.SearchMode != nil && *f.SearchMode == "fts" {
			if ftsPh == "" {
				ftsPh = params.Push(TextBind(term))
			}
			parts = append(
				parts,
				"to_tsvector('simple', "+expr+") @@ plainto_tsquery('simple', "+ftsPh+")",
			)
			continue
		}
		if likePh == "" {
			likePh = params.Push(TextBind(ilikeEscape(term)))
		}
		parts = append(parts, expr+" ILIKE "+likePh)
	}
	if len(parts) == 0 {
		return "", false
	}
	return "(" + strings.Join(parts, " OR ") + ")", true
}

func boolOrFalse(p *bool) bool { return p != nil && *p }

// ilikeEscape escapes \, %, _ so a substring-search value can't inject SQL wildcards.
func ilikeEscape(value string) string {
	var b strings.Builder
	for _, c := range value {
		if c == '\\' || c == '%' || c == '_' {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return "%" + b.String() + "%"
}
