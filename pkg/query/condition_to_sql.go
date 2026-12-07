// The one deliberate deviation from the original: comparisons are typed per-column (UUID vs
// timestamptz vs text) and fallible, instead of relying on implicit text-parameter type
// inference. A policy condition comparing createdBy/updatedBy to a non-UUID-shaped value, or a
// createdAt/updatedAt condition to an unparseable timestamp, is a clear error at query-build
// time rather than a silent wrong-type comparison.
package query

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

const castNumeric = "::numeric"

type colType int

const (
	colUUID colType = iota
	colText
	colTimestamptz
	colNumber
	colBool
	colDate
	colJSON
)

// colTypeForKind is the typed-column counterpart of sortColForKind for policy conditions.
func colTypeForKind(kind metadata.FieldKind) colType {
	switch kind {
	case metadata.KindNumber, metadata.KindMoney:
		return colNumber
	case metadata.KindBoolean:
		return colBool
	case metadata.KindDate:
		return colDate
	case metadata.KindDatetime:
		return colTimestamptz
	case metadata.KindReference, metadata.KindID:
		return colUUID
	case metadata.KindJSON:
		return colJSON
	default:
		return colText
	}
}

// CrossRecordConditionInListError: a record-level policy's condition uses a dotted cross-record
// attribute path (e.g. "project.ownerId") that List can't resolve. Deterministic and permanent
// for as long as the policy stays configured this way.
type CrossRecordConditionInListError struct{ Message string }

func (e *CrossRecordConditionInListError) Error() string { return e.Message }

// UnsupportedContainsConditionInListError: a record-level policy's condition uses Contains/
// NotContains — refused rather than silently mistranslated. See conditionToSQL's switch arm.
type UnsupportedContainsConditionInListError struct{ Message string }

func (e *UnsupportedContainsConditionInListError) Error() string { return e.Message }

// fieldExpression: a dotted attribute path names a cross-record condition that list()'s
// SQL-generation path has no equivalent for (would need JOIN support, not built) — rejected
// explicitly rather than silently looking up a JSONB key that can never exist (which would make
// an eq condition never match and a deny condition never fire — wrong in the unsafe direction).
func fieldExpression(fieldName string, params *ParamBuilder) (string, colType, error) {
	for _, c := range fieldName {
		if c == '.' {
			return "", 0, &CrossRecordConditionInListError{Message: fmt.Sprintf(
				"policy condition attribute %q is a cross-record path, not supported in "+
					"list() queries — cross-record conditions only apply to single-record operations "+
					"(get/update/delete/transition)", fieldName)}
		}
	}
	switch fieldName {
	case "createdBy":
		return "created_by", colUUID, nil
	case "updatedBy":
		return "updated_by", colUUID, nil
	case "status":
		return "status", colText, nil
	case "createdAt":
		return "created_at", colTimestamptz, nil
	case "updatedAt":
		return "updated_at", colTimestamptz, nil
	default:
		f, ok := params.field(fieldName)
		if !ok {
			// Not a declared field: nothing can equal it. NULL keeps a condition on a field no
			// record has behaving as it always did (never true).
			return "NULL::text", colText, nil
		}
		ct := colTypeForKind(f.Kind)
		if ct == colJSON {
			return `"` + f.Name + `"::text`, colText, nil
		}
		return `"` + f.Name + `"`, ct, nil
	}
}

func resolveValue(
	value permission.PolicyValue,
	context *permission.RequestContext,
) json.RawMessage {
	if value.IsFromContext() {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(context.ToValue(), &obj); err == nil {
			if v, ok := obj[value.FromContext]; ok {
				return v
			}
		}
		return json.RawMessage("null")
	}
	return value.Literal
}

func jsonScalarToText(value json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(value, &s); err == nil {
		return s, nil
	}
	var b bool
	if err := json.Unmarshal(value, &b); err == nil {
		return strconv.FormatBool(b), nil
	}
	var n json.Number
	if err := json.Unmarshal(value, &n); err == nil {
		return n.String(), nil
	}
	return "", fmt.Errorf(
		"policy condition value must be a string, bool, or number, got %s",
		string(value),
	)
}

func bindScalar(ct colType, value json.RawMessage, params *ParamBuilder) (string, error) {
	switch ct {
	case colUUID:
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			return "", fmt.Errorf("expected a UUID string, got %s", string(value))
		}
		u, err := uuid.Parse(s)
		if err != nil {
			return "", err
		}
		return params.Push(UUIDBind(u)), nil
	default:
		return bindCast(ct, value, params)
	}
}

// bindCast binds a scalar as text and casts it to the column's type.
func bindCast(ct colType, value json.RawMessage, params *ParamBuilder) (string, error) {
	text, err := jsonScalarToText(value)
	if err != nil {
		return "", err
	}
	return params.Push(TextBind(text)) + ct.castSuffix(), nil
}

// castSuffix is what turns a bound text into the column's type; text needs nothing.
func (t colType) castSuffix() string {
	switch t {
	case colTimestamptz:
		return "::timestamptz"
	case colNumber:
		return castNumeric
	case colBool:
		return "::boolean"
	case colDate:
		return "::date"
	default:
		return ""
	}
}

// comparableExprAndValue builds the (lhs, rhs) pair for a gt/gte/lt/lte comparison — ordering
// needs a real numeric cast when comparing against a JSON number (a bare text comparison would
// sort "9" after "10"), so the cast is chosen from the value being compared against. A
// Timestamptz field always casts the bound side to match its own real column type; a Uuid field
// has no meaningful ordering for this use case and is rejected outright.
func comparableExprAndValue(
	expr string,
	ct colType,
	expected json.RawMessage,
	params *ParamBuilder,
) (string, string, error) {
	switch ct {
	case colUUID:
		return "", "", fmt.Errorf("gt/gte/lt/lte is not supported on a UUID-typed field")
	case colBool:
		return "", "", fmt.Errorf("gt/gte/lt/lte is not supported on a boolean field")
	case colTimestamptz, colDate, colNumber:
		rhs, err := bindCast(ct, expected, params)
		return expr, rhs, err
	}
	var n json.Number
	if err := json.Unmarshal(expected, &n); err == nil {
		rhs, err := bindCast(colNumber, expected, params)
		return "(" + expr + ")" + castNumeric, rhs, err
	}
	rhs, err := bindScalar(ct, expected, params)
	return expr, rhs, err
}

// ConditionToSQL turns one policy condition into a boolean SQL expression, binding its values.
func ConditionToSQL(
	condition *permission.PolicyCondition,
	context *permission.RequestContext,
	params *ParamBuilder,
) (string, error) {
	switch {
	case condition.All != nil:
		return junctionSQL(condition.All, "true", " AND ", context, params)
	case condition.Any != nil:
		return junctionSQL(condition.Any, "false", " OR ", context, params)
	default:
		return leafSQL(condition, context, params)
	}
}

// junctionSQL joins the children with sep; none at all is the constant empty.
func junctionSQL(
	children []permission.PolicyCondition,
	empty, sep string,
	context *permission.RequestContext,
	params *ParamBuilder,
) (string, error) {
	if len(children) == 0 {
		return empty, nil
	}
	clauses := make([]string, len(children))
	for i := range children {
		c, err := ConditionToSQL(&children[i], context, params)
		if err != nil {
			return "", err
		}
		clauses[i] = c
	}
	return "(" + joinSQL(clauses, sep) + ")", nil
}

func leafSQL(
	condition *permission.PolicyCondition,
	context *permission.RequestContext,
	params *ParamBuilder,
) (string, error) {
	// A `$ctx.` attribute is the same value for every row of this request, so it is evaluated
	// here and folded to a constant instead of becoming a column reference.
	if permission.IsContextAttribute(condition.Attribute) {
		passed := permission.EvaluateCondition(*condition, nil, context).IsPassed()
		return strconv.FormatBool(passed), nil
	}
	if strings.HasPrefix(condition.Attribute, permission.WorkflowAttributePrefix) {
		return "", fmt.Errorf(
			"%s attributes are only available to workflow guards and validators, not to record policies",
			permission.WorkflowAttributePrefix,
		)
	}
	expr, ct, err := fieldExpression(condition.Attribute, params)
	if err != nil {
		return "", err
	}
	expected := resolveValue(condition.Value, context)

	switch condition.Op {
	case permission.OpEq:
		return equalitySQL(expr, " = ", ct, expected, params)
	case permission.OpNeq:
		return equalitySQL(expr, " != ", ct, expected, params)
	case permission.OpIn:
		return membershipSQL(expr+" IN ", "false", ct, expected, params)
	case permission.OpNotIn:
		return membershipSQL(expr+" NOT IN ", "true", ct, expected, params)
	case permission.OpGt, permission.OpGte, permission.OpLt, permission.OpLte:
		lhs, rhs, err := comparableExprAndValue(expr, ct, expected, params)
		if err != nil {
			return "", err
		}
		return lhs + orderingOperators[condition.Op] + rhs, nil
	case permission.OpContains, permission.OpNotContains:
		// Contains/NotContains were added for context-subject conditions — those never reach
		// here at all. A record-level policy could still declare one against an array-shaped
		// JSONB field, which this function can't push into SQL: fieldExpression's
		// jsonb_extract_path_text returns the array's own text rendering, not a queryable
		// JSONB value a containment operator could use. Refused loudly rather than silently
		// building an always-false or wrong comparison.
		return "", &UnsupportedContainsConditionInListError{Message: fmt.Sprintf(
			"policy condition attribute %q uses 'contains'/'notContains', not supported in "+
				"list() queries against a record field — only against a context-subject attribute, which "+
				"is evaluated in-process and never reaches SQL generation", condition.Attribute)}
	default:
		return "", fmt.Errorf("unknown condition op %q", condition.Op)
	}
}

var orderingOperators = map[permission.ConditionOp]string{
	permission.OpGt:  " > ",
	permission.OpGte: " >= ",
	permission.OpLt:  " < ",
	permission.OpLte: " <= ",
}

func equalitySQL(
	expr, operator string,
	ct colType,
	expected json.RawMessage,
	params *ParamBuilder,
) (string, error) {
	ph, err := bindScalar(ct, expected, params)
	if err != nil {
		return "", err
	}
	return expr + operator + ph, nil
}

// membershipSQL is `<prefix>(values)`; an empty (or non-list) value is the constant empty.
func membershipSQL(
	prefix, empty string,
	ct colType,
	expected json.RawMessage,
	params *ParamBuilder,
) (string, error) {
	var values []json.RawMessage
	_ = json.Unmarshal(expected, &values)
	if len(values) == 0 {
		return empty, nil
	}
	phs := make([]string, len(values))
	for i, v := range values {
		ph, err := bindScalar(ct, v, params)
		if err != nil {
			return "", err
		}
		phs[i] = ph
	}
	return prefix + "(" + joinSQL(phs, ", ") + ")", nil
}

func joinSQL(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

// RecordPolicyWhereClause builds the WHERE fragment for record-level (ABAC) read policies —
// every other permission-decision entry point bypasses policy evaluation for admin, so this
// does too.
//
// Deny-overrides-allow needs its own handling here, separate from EvaluatePolicies — that
// function evaluates one already-fetched record; this one builds a WHERE clause that filters
// many rows in the database without fetching them first, so deny/allow conditions both become
// SQL fragments: (allow1 OR allow2 OR ...) AND NOT (deny1 OR deny2 OR ...).
//
// Returns ("", false) for "no restriction" (admin, or no rows at all).
func RecordPolicyWhereClause(
	rows []permission.PolicyRow,
	context *permission.RequestContext,
	params *ParamBuilder,
) (string, bool, error) {
	if len(rows) == 0 || context.IsAdmin() {
		return "", false, nil
	}

	var matching []permission.PolicyRow
	for _, row := range rows {
		if permission.RoleGatePassed(row.Roles, row.HasRoles, context.Roles) {
			matching = append(matching, row)
		}
	}

	allowRows := withEffect(matching, permission.EffectAllow)
	if len(allowRows) == 0 {
		// Same semantics this always had for "nothing matched": the mere existence of
		// record-level policies for this entity/action switches from "unrestricted" to "must
		// match an allow to be visible" — a deny-only match still grants nothing.
		return "false", true, nil
	}
	allowSQL, err := anyRowSQL(allowRows, context, params)
	if err != nil {
		return "", false, err
	}

	denyRows := withEffect(matching, permission.EffectDeny)
	if len(denyRows) == 0 {
		return allowSQL, true, nil
	}
	denySQL, err := anyRowSQL(denyRows, context, params)
	if err != nil {
		return "", false, err
	}
	return "(" + allowSQL + " AND NOT " + denySQL + ")", true, nil
}

func withEffect(
	rows []permission.PolicyRow,
	effect permission.PolicyEffect,
) []permission.PolicyRow {
	var out []permission.PolicyRow
	for _, r := range rows {
		if r.Effect == effect {
			out = append(out, r)
		}
	}
	return out
}

// anyRowSQL is true when any row matches; a row with no condition always does.
func anyRowSQL(
	rows []permission.PolicyRow,
	context *permission.RequestContext,
	params *ParamBuilder,
) (string, error) {
	clauses := make([]string, len(rows))
	for i, row := range rows {
		clauses[i] = "true"
		if row.Condition == nil {
			continue
		}
		c, err := ConditionToSQL(row.Condition, context, params)
		if err != nil {
			return "", err
		}
		clauses[i] = c
	}
	return "(" + joinSQL(clauses, " OR ") + ")", nil
}
