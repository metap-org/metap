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
	_, err := permissions.ScopedTenant(context)
	if err != nil {
		return nil, err
	}

	var listView *metadata.EntityListView
	if input.ListView != nil {
		for i := range entity.ListViews {
			if entity.ListViews[i].Name == *input.ListView {
				listView = &entity.ListViews[i]
				break
			}
		}
		if listView == nil {
			return nil, &UnknownListViewError{Name: *input.ListView}
		}
	} else if len(entity.ListViews) > 0 {
		listView = &entity.ListViews[0]
	}

	maxLimit := int64(100)
	if listView != nil {
		maxLimit = int64(listView.MaxLimit)
	}
	limit := input.Limit
	if limit > maxLimit {
		limit = maxLimit
	}

	if input.Offset < 0 || input.Offset > MaxListOffset {
		return nil, &InvalidOffsetError{
			Message: fmt.Sprintf("`offset` must be between 0 and %d.", MaxListOffset),
		}
	}
	if input.Offset > 0 && input.Cursor != nil {
		return nil, &InvalidOffsetError{Message: "`offset` and `cursor` cannot be combined."}
	}

	params := NewParamBuilder()
	params.SetEntity(entity)
	var conditions []string

	conditions = append(conditions, "deleted = false")

	if recordCondition, ok, err := recordVisibility(
		entity,
		recordReadPolicies,
		context,
		params,
		opts,
	); err != nil {
		return nil, err
	} else if ok {
		conditions = append(conditions, recordCondition)
	}

	allowedFilterFields := map[string]bool{}
	if listView != nil {
		for _, f := range listView.Filters {
			allowedFilterFields[f] = true
		}
	}
	fieldsByName := map[string]*metadata.EntityField{}
	for i := range entity.Fields {
		fieldsByName[entity.Fields[i].Name] = &entity.Fields[i]
	}

	for _, kv := range input.Filters {
		field, value := kv[0], kv[1]
		if !allowedFilterFields[field] {
			return nil, &UnknownFilterError{Field: field}
		}

		fieldDef := fieldsByName[field]
		fieldExpr, fieldColType := sortFieldExpression(field, fieldDef, params)

		isFTS := fieldDef != nil && boolOrFalse(fieldDef.Searchable) &&
			fieldDef.SearchMode != nil &&
			*fieldDef.SearchMode == "fts"
		isSubstringSearch := fieldDef != nil && boolOrFalse(fieldDef.Searchable) && !isFTS

		switch {
		case isFTS:
			ph := params.Push(TextBind(value))
			conditions = append(
				conditions,
				"to_tsvector('simple', "+fieldExpr+") @@ plainto_tsquery('simple', "+ph+")",
			)
		case isSubstringSearch:
			ph := params.Push(TextBind(ilikeEscape(value)))
			conditions = append(conditions, fieldExpr+" ILIKE "+ph)
		case value == "":
			// ?field= (empty value) means "field is unset" — the common REST convention. Binding
			// "" as $n::uuid (or any other typed cast) fails outright at the DB with "invalid
			// input syntax". field_expr IS NULL is correct for both storage shapes.
			conditions = append(conditions, fieldExpr+" IS NULL")
		default:
			ph := params.Push(TextBind(value))
			conditions = append(conditions, fieldExpr+" = "+ph+fieldColType.castSuffix())
		}
	}

	if input.Search != nil && strings.TrimSpace(*input.Search) != "" {
		cond, ok := searchCondition(entity, strings.TrimSpace(*input.Search), params)
		if !ok {
			return nil, &SearchNotSupportedError{Entity: entity.Name}
		}
		conditions = append(conditions, cond)
	}

	var jqlOrderField string
	var jqlOrderDesc, hasJqlOrder bool
	if input.JQL != nil {
		whereSQL, hasWhere, orderField, orderDesc, hasOrder, err := ParseAndCompileJQL(
			*input.JQL,
			entity,
			params,
		)
		if err != nil {
			return nil, err
		}
		if hasWhere {
			conditions = append(conditions, whereSQL)
		}
		jqlOrderField, jqlOrderDesc, hasJqlOrder = orderField, orderDesc, hasOrder
	}

	sortableFields := map[string]bool{"createdAt": true, "updatedAt": true}
	for _, f := range entity.Fields {
		if boolOrFalse(f.Sortable) {
			sortableFields[f.Name] = true
		}
	}

	// JQL's own ORDER BY (already validated sortable) takes priority over the plain ?sort= param
	// when both are present.
	var effectiveSort *string
	if hasJqlOrder {
		s := jqlOrderField
		if jqlOrderDesc {
			s = "-" + s
		}
		effectiveSort = &s
	} else {
		effectiveSort = input.Sort
	}

	resolvedSortPtr := parseSort(effectiveSort, sortableFields)
	if resolvedSortPtr == nil && listView != nil {
		resolvedSortPtr = parseSort(listView.DefaultSort, sortableFields)
	}
	var resolvedSort ResolvedSort
	if resolvedSortPtr != nil {
		resolvedSort = *resolvedSortPtr
	} else {
		resolvedSort = ResolvedSort{
			Field:      "createdAt",
			Descending: true,
		}
	}

	sortFieldDef := fieldsByName[resolvedSort.Field]
	sortExpr, sortColT := sortFieldExpression(resolvedSort.Field, sortFieldDef, params)

	countWhereSQL := strings.Join(conditions, " AND ")

	if input.Cursor != nil {
		cursor, ok := DecodeCursor(*input.Cursor)
		if !ok {
			return nil, &InvalidCursorError{Message: "Cursor does not match the current sort"}
		}

		wantDir := SortAsc
		if resolvedSort.Descending {
			wantDir = SortDesc
		}
		if cursor.Field != resolvedSort.Field || cursor.Dir != wantDir {
			return nil, &InvalidCursorError{Message: "Cursor does not match the current sort"}
		}

		cursorID, err := uuid.Parse(cursor.ID)
		if err != nil {
			return nil, &InvalidCursorError{Message: "Cursor does not match the current sort"}
		}
		var valuePh *string
		if cursor.Value != nil {
			ph := bindCursorValue(sortColT, *cursor.Value, params)
			valuePh = &ph
		}
		idPh := params.Push(UUIDBind(cursorID))

		conditions = append(
			conditions,
			cursorCondition(sortExpr, resolvedSort.Descending, valuePh, idPh),
		)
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
