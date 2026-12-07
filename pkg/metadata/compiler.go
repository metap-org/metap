package metadata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/metap-org/metap/pkg/permission"
)

// implicitSystemFields are always present on every entity's underlying row regardless of
// declared fields.
var implicitSystemFields = map[string]bool{"createdAt": true, "updatedAt": true}

type ValidationError struct {
	Entity string
	Issues []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("Invalid metadata for entity %q: %s", e.Entity, strings.Join(e.Issues, "; "))
}

// hashShape is the deterministic-hash input shape — label/fields/listViews/workflow.
type hashShape struct {
	Label     string           `json:"label"`
	Fields    []EntityField    `json:"fields"`
	ListViews []EntityListView `json:"listViews"`
	Workflow  *EntityWorkflow  `json:"workflow,omitempty"`
}

// Hash is a deterministic SHA-256 over the entity's shape — label/fields/listViews/workflow.
// Go's encoding/json has no such global key-sorting pass for nested maps it encounters during
// marshal of a typed struct — map[string]T values ARE sorted by Go's encoder, but struct fields are
// emitted in declaration order, which already matches this struct's declared field order here. The
// two encoders therefore produce byte-identical output for this specific shape (no map-typed field
// exists on EntityField/EntityListView/ EntityWorkflow themselves — EnumTones/SetFields are the
// only maps in this whole metadata shape and neither is part of hashShape). A future field added as
// a map type would need this re-checked.
func Hash(entity EntityDefinition) (string, error) {
	shape := hashShape{
		Label:     entity.Label,
		Fields:    entity.Fields,
		ListViews: entity.ListViews,
		Workflow:  entity.Workflow,
	}
	b, err := json.Marshal(shape)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:]), nil
}

func isSafeFieldName(name string) bool {
	if name == "" {
		return false
	}
	if !isASCIIAlpha(name[0]) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isASCIIAlnum(name[i]) && name[i] != '_' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
func isASCIIAlnum(b byte) bool { return isASCIIAlpha(b) || (b >= '0' && b <= '9') }
func isASCIILower(b byte) bool { return b >= 'a' && b <= 'z' }
func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

// platformTablePrefix is what the platform's own tables start with; a bare entity table shares
// their schema.
const platformTablePrefix = "meta_"

// removedSharedTable is the table_name the old generic records mode used for every entity.
const removedSharedTable = "records"

func isSafeIdentSegment(segment string) bool {
	if segment == "" || !isASCIILower(segment[0]) {
		return false
	}
	for i := 0; i < len(segment); i++ {
		if !isASCIILower(segment[i]) && !isASCIIDigit(segment[i]) && segment[i] != '_' {
			return false
		}
	}
	return true
}

func Validate(entity EntityDefinition) error {
	var issues []string
	fieldNames := map[string]bool{}

	for _, field := range entity.Fields {
		if fieldNames[field.Name] {
			issues = append(issues, fmt.Sprintf("duplicate field name %q", field.Name))
		}
		fieldNames[field.Name] = true

		if !isSafeFieldName(field.Name) {
			issues = append(
				issues,
				fmt.Sprintf("field name %q must match ^[A-Za-z][A-Za-z0-9_]*$", field.Name),
			)
		}
		if field.Kind == KindEnum && len(field.EnumValues) == 0 {
			issues = append(
				issues,
				fmt.Sprintf("field %q is kind \"enum\" but declares no enumValues", field.Name),
			)
		}
		if field.Widget != nil {
			allowed, known := widgetKinds[*field.Widget]
			switch {
			case !known:
				issues = append(
					issues,
					fmt.Sprintf("field %q declares unknown widget %q", field.Name, *field.Widget),
				)
			case !slices.Contains(allowed, field.Kind):
				issues = append(
					issues,
					fmt.Sprintf(
						"field %q is kind %q, which widget %q does not support",
						field.Name,
						field.Kind,
						*field.Widget,
					),
				)
			case (*field.Widget == WidgetMultiSelect || *field.Widget == WidgetCheckboxGroup) && len(field.EnumValues) == 0:
				issues = append(
					issues,
					fmt.Sprintf(
						"field %q uses widget %q but declares no enumValues",
						field.Name,
						*field.Widget,
					),
				)
			}
		}
		if field.Kind == KindReference && field.RefEntity == nil {
			issues = append(
				issues,
				fmt.Sprintf("field %q is kind \"reference\" but declares no refEntity", field.Name),
			)
		}

		isNumeric := field.Kind == KindNumber || field.Kind == KindMoney
		if !isNumeric && (field.Min != nil || field.Max != nil) {
			issues = append(
				issues,
				fmt.Sprintf(
					"field %q declares min/max but is kind %q, not number/money",
					field.Name,
					field.Kind,
				),
			)
		}
		if field.Min != nil && field.Max != nil && *field.Min > *field.Max {
			issues = append(
				issues,
				fmt.Sprintf(
					"field %q has min (%v) greater than max (%v)",
					field.Name,
					*field.Min,
					*field.Max,
				),
			)
		}

		if field.Kind != KindString && (field.MinLength != nil || field.MaxLength != nil) {
			issues = append(
				issues,
				fmt.Sprintf(
					"field %q declares minLength/maxLength but is kind %q, not string",
					field.Name,
					field.Kind,
				),
			)
		}
		if field.MinLength != nil && field.MaxLength != nil && *field.MinLength > *field.MaxLength {
			issues = append(
				issues,
				fmt.Sprintf(
					"field %q has minLength (%v) greater than maxLength (%v)",
					field.Name,
					*field.MinLength,
					*field.MaxLength,
				),
			)
		}
	}

	computedFieldNames := map[string]bool{}
	for _, f := range entity.Fields {
		if f.Computed != nil {
			computedFieldNames[f.Name] = true
		}
	}
	for _, field := range entity.Fields {
		if field.Computed == nil {
			continue
		}
		computed := field.Computed

		if field.Kind != KindString {
			issues = append(issues, fmt.Sprintf(
				"field %q declares computed but is kind %q, not string (v1 only supports string template expressions)",
				field.Name,
				field.Kind,
			))
		}
		if boolVal(field.Required) {
			issues = append(issues, fmt.Sprintf(
				"field %q declares computed and required — the server always overwrites a computed field's value, required makes no sense here",
				field.Name,
			))
		}
		if boolVal(field.Searchable) || boolVal(field.Sortable) {
			issues = append(issues, fmt.Sprintf(
				"field %q declares computed and searchable/sortable — not supported in v1, there is no materialize step yet (see docs/features/13-computed-derived-field.md)",
				field.Name,
			))
		}

		for _, dep := range computed.DependsOn {
			switch {
			case dep == field.Name:
				issues = append(
					issues,
					fmt.Sprintf("field %q has computed.dependsOn referencing itself", field.Name),
				)
			case computedFieldNames[dep]:
				issues = append(issues, fmt.Sprintf(
					"field %q has computed.dependsOn referencing another computed field %q — chaining computed fields is not supported in v1",
					field.Name,
					dep,
				))
			case !fieldNames[dep]:
				issues = append(
					issues,
					fmt.Sprintf(
						"field %q has computed.dependsOn referencing unknown field %q",
						field.Name,
						dep,
					),
				)
			}
		}

		dependsOnSet := map[string]bool{}
		for _, d := range computed.DependsOn {
			dependsOnSet[d] = true
		}
		for _, token := range ExpressionTokens(computed.Expression) {
			if !dependsOnSet[token] {
				issues = append(issues, fmt.Sprintf(
					"field %q has computed.expression referencing \"{%s}\" which is not listed in dependsOn",
					field.Name,
					token,
				))
			}
		}
	}

	isKnownField := func(name string) bool { return fieldNames[name] || implicitSystemFields[name] }

	for _, listView := range entity.ListViews {
		for _, fieldName := range listView.Fields {
			if !isKnownField(fieldName) {
				issues = append(
					issues,
					fmt.Sprintf(
						"listView %q references unknown field %q",
						listView.Name,
						fieldName,
					),
				)
			}
		}
		for _, fieldName := range listView.Filters {
			if !isKnownField(fieldName) {
				issues = append(
					issues,
					fmt.Sprintf(
						"listView %q filters on unknown field %q",
						listView.Name,
						fieldName,
					),
				)
			}
		}
		if listView.DefaultSort != nil {
			sortField := strings.TrimPrefix(*listView.DefaultSort, "-")
			if !isKnownField(sortField) {
				issues = append(
					issues,
					fmt.Sprintf(
						"listView %q defaultSort references unknown field %q",
						listView.Name,
						sortField,
					),
				)
			}
		}
	}

	if workflow := entity.Workflow; workflow != nil {
		if !fieldNames[workflow.StateField] {
			issues = append(
				issues,
				fmt.Sprintf("workflow.stateField %q is not a declared field", workflow.StateField),
			)
		}
		if workflow.InitialState == "" {
			issues = append(issues, "workflow.initialState must be a non-empty string")
		}
		for _, state := range workflow.TerminalStates {
			if state == "" {
				issues = append(issues, "workflow.terminalStates contains an empty string")
			}
		}

		transitionActions := map[string]bool{}
		for _, transition := range workflow.Transitions {
			transitionActions[transition.Action] = true
		}

		seenTransitionKeys := map[string]bool{}
		for _, transition := range workflow.Transitions {
			if transition.GuardMessage != "" && transition.Guard == nil {
				issues = append(
					issues,
					fmt.Sprintf("transition %q has guardMessage but no guard", transition.Action),
				)
			}
			if transition.ValidatorMessage != "" && transition.Validator == nil {
				issues = append(
					issues,
					fmt.Sprintf(
						"transition %q has validatorMessage but no validator",
						transition.Action,
					),
				)
			}
			for _, condition := range []*permission.PolicyCondition{transition.Guard, transition.Validator} {
				if condition == nil {
					continue
				}
				for _, attribute := range conditionAttributes(*condition) {
					rest, ok := strings.CutPrefix(attribute, permission.WorkflowAttributePrefix)
					if !ok {
						continue
					}
					action, ok := strings.CutPrefix(rest, "actors.")
					if !ok || action == "" || strings.Contains(action, ".") {
						issues = append(issues, fmt.Sprintf(
							"transition %q condition attribute %q: only %sactors.<action> is supported",
							transition.Action,
							attribute,
							permission.WorkflowAttributePrefix,
						))
					} else if !transitionActions[action] {
						issues = append(issues, fmt.Sprintf(
							"transition %q condition attribute %q references unknown workflow action %q",
							transition.Action,
							attribute,
							action,
						))
					}
				}
			}

			if transition.From == "" || transition.To == "" || transition.Action == "" {
				issues = append(issues, fmt.Sprintf(
					"workflow transition is missing from/to/action: {\"from\":%q,\"to\":%q,\"action\":%q}",
					transition.From,
					transition.To,
					transition.Action,
				))
				continue
			}
			key := transition.From + "::" + transition.Action
			if seenTransitionKeys[key] {
				issues = append(
					issues,
					fmt.Sprintf(
						"duplicate transition action %q from state %q",
						transition.Action,
						transition.From,
					),
				)
			}
			seenTransitionKeys[key] = true

			for fieldName := range transition.SetFields {
				if fieldName == workflow.StateField {
					issues = append(issues, fmt.Sprintf(
						"transition %q setFields sets %q, which is stateField — use `to` instead",
						transition.Action,
						fieldName,
					))
				} else if !isKnownField(fieldName) {
					issues = append(
						issues,
						fmt.Sprintf(
							"transition %q setFields references unknown field %q",
							transition.Action,
							fieldName,
						),
					)
				}
			}
		}

		var stateEnumValues []string
		for _, f := range entity.Fields {
			if f.Name == workflow.StateField && f.Kind == KindEnum {
				stateEnumValues = f.EnumValues
				break
			}
		}
		if stateEnumValues != nil {
			enumSet := map[string]bool{}
			for _, v := range stateEnumValues {
				enumSet[v] = true
			}
			if workflow.InitialState != "" && !enumSet[workflow.InitialState] {
				issues = append(issues, fmt.Sprintf(
					"workflow.initialState %q is not one of stateField %q's enumValues",
					workflow.InitialState,
					workflow.StateField,
				))
			}
			for _, state := range workflow.TerminalStates {
				if state != "" && !enumSet[state] {
					issues = append(issues, fmt.Sprintf(
						"workflow.terminalStates contains %q, not one of stateField %q's enumValues",
						state,
						workflow.StateField,
					))
				}
			}
			for _, transition := range workflow.Transitions {
				if transition.From == "" || transition.To == "" {
					continue
				}
				if !enumSet[transition.From] {
					issues = append(issues, fmt.Sprintf(
						"workflow transition %q has from-state %q, not one of stateField %q's enumValues",
						transition.Action,
						transition.From,
						workflow.StateField,
					))
				}
				if !enumSet[transition.To] {
					issues = append(issues, fmt.Sprintf(
						"workflow transition %q has to-state %q, not one of stateField %q's enumValues",
						transition.Action,
						transition.To,
						workflow.StateField,
					))
				}
			}
		}
	}

	// "schema.table", or a bare "table" that lives in the connection's current schema.
	tableNameSegments := strings.Split(entity.TableName, ".")
	tableNameOK := len(tableNameSegments) <= 2
	for _, seg := range tableNameSegments {
		if !isSafeIdentSegment(seg) {
			tableNameOK = false
		}
	}
	if !tableNameOK {
		issues = append(issues, fmt.Sprintf(
			"tableName %q must be ^[a-z][a-z0-9_]*$, optionally schema-qualified",
			entity.TableName,
		))
	}
	if entity.TableName == removedSharedTable {
		issues = append(issues, fmt.Sprintf(
			"tableName %q was the shared table of every entity, which is gone: each entity has its own",
			entity.TableName,
		))
	}
	if len(tableNameSegments) == 1 && strings.HasPrefix(entity.TableName, platformTablePrefix) {
		issues = append(issues, fmt.Sprintf(
			"tableName %q takes the %q prefix of the platform's own tables",
			entity.TableName,
			platformTablePrefix,
		))
	}

	for _, field := range entity.Fields {
		if !boolVal(field.System) {
			continue
		}
		if boolVal(field.Required) {
			issues = append(
				issues,
				fmt.Sprintf("system field %q cannot be required: users never write it", field.Name),
			)
		}
		if field.Computed != nil {
			issues = append(
				issues,
				fmt.Sprintf("field %q cannot be both system and computed", field.Name),
			)
		}
		if entity.Workflow != nil && entity.Workflow.StateField == field.Name {
			issues = append(
				issues,
				fmt.Sprintf("workflow state field %q cannot be a system field", field.Name),
			)
		}
	}

	seenActions := map[string]bool{}
	for _, action := range entity.Actions {
		if !isActionName(action.Name) {
			issues = append(
				issues,
				fmt.Sprintf("action name %q must match ^[a-z][A-Za-z0-9]*$", action.Name),
			)
		}
		if seenActions[action.Name] {
			issues = append(issues, fmt.Sprintf("duplicate action name %q", action.Name))
		}
		seenActions[action.Name] = true
		if action.Scope != ActionScopeRecord && action.Scope != ActionScopeEntity {
			issues = append(
				issues,
				fmt.Sprintf(
					"action %q scope %q must be \"record\" or \"entity\"",
					action.Name,
					action.Scope,
				),
			)
		}
		if action.Requires != "" && !slices.Contains(ActionRequirements, action.Requires) {
			issues = append(
				issues,
				fmt.Sprintf(
					"action %q requires %q, which is not one of %v",
					action.Name,
					action.Requires,
					ActionRequirements,
				),
			)
		}
		switch declared := action.Requires != "" || len(action.Roles) > 0; {
		case !declared && !action.AnyMember:
			issues = append(
				issues,
				fmt.Sprintf(
					"action %q does not say who may run it: set requires, roles or anyMember",
					action.Name,
				),
			)
		case declared && action.AnyMember:
			issues = append(
				issues,
				fmt.Sprintf(
					"action %q sets anyMember together with requires or roles",
					action.Name,
				),
			)
		}
		seenRoles := map[string]bool{}
		for _, role := range action.Roles {
			if role == "" {
				issues = append(issues, fmt.Sprintf("action %q lists an empty role", action.Name))
			}
			if seenRoles[role] {
				issues = append(
					issues,
					fmt.Sprintf("action %q lists role %q twice", action.Name, role),
				)
			}
			seenRoles[role] = true
		}
	}

	seenScopeTypes := map[string]bool{}
	for _, scope := range entity.Scopes {
		switch {
		case !isScopeTypeName(scope.Type):
			issues = append(
				issues,
				fmt.Sprintf("scopes entry type %q must match ^[a-z][a-z0-9_]*$", scope.Type),
			)
		case seenScopeTypes[scope.Type]:
			issues = append(
				issues,
				fmt.Sprintf("scopes has more than one entry for type %q", scope.Type),
			)
		}
		seenScopeTypes[scope.Type] = true
		if scope.Field != "id" && !fieldNames[scope.Field] {
			issues = append(
				issues,
				fmt.Sprintf(
					"scopes entry %q references unknown field %q (use \"id\" for the record itself)",
					scope.Type,
					scope.Field,
				),
			)
		}
		if scope.Field == "id" && scope.Array {
			issues = append(
				issues,
				fmt.Sprintf("scopes entry %q: the record id cannot be a list", scope.Type),
			)
		}
	}

	seenFieldSets := map[string]bool{}
	for _, constraint := range entity.UniqueConstraints {
		if len(constraint.Fields) < 2 {
			issues = append(issues, fmt.Sprintf(
				"uniqueConstraints entry %v needs >= 2 fields — a single field belongs on that field's own \"unique\" flag instead",
				constraint.Fields,
			))
			continue
		}
		namesInConstraint := map[string]bool{}
		for _, name := range constraint.Fields {
			if !fieldNames[name] {
				issues = append(
					issues,
					fmt.Sprintf(
						"uniqueConstraints entry %v references unknown field %q",
						constraint.Fields,
						name,
					),
				)
			}
			if namesInConstraint[name] {
				issues = append(
					issues,
					fmt.Sprintf(
						"uniqueConstraints entry %v lists field %q more than once",
						constraint.Fields,
						name,
					),
				)
			}
			namesInConstraint[name] = true
		}
		sorted := append([]string{}, constraint.Fields...)
		sort.Strings(sorted)
		key := strings.Join(sorted, "\x00")
		if seenFieldSets[key] {
			issues = append(
				issues,
				fmt.Sprintf(
					"uniqueConstraints has more than one entry over the same field set %v",
					constraint.Fields,
				),
			)
		}
		seenFieldSets[key] = true
	}

	if audit := entity.Audit; audit != nil {
		seen := map[string]bool{}
		for _, name := range audit.RedactedFields {
			if !fieldNames[name] {
				issues = append(
					issues,
					fmt.Sprintf("audit.redactedFields references unknown field %q", name),
				)
			}
			if seen[name] {
				issues = append(
					issues,
					fmt.Sprintf("audit.redactedFields lists field %q more than once", name),
				)
			}
			seen[name] = true
		}
		if audit.Parent != "" && entity.AuditParentEntity() == "" {
			issues = append(
				issues,
				fmt.Sprintf(
					"audit.parent %q must name a reference field with refEntity",
					audit.Parent,
				),
			)
		}
	}

	entityNameOK := strings.Contains(entity.Name, ".")
	for _, seg := range strings.Split(entity.Name, ".") {
		if !isSafeIdentSegment(seg) {
			entityNameOK = false
		}
	}
	if !entityNameOK {
		issues = append(
			issues,
			fmt.Sprintf(
				"entity name %q must be a dotted ^[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)+$ name",
				entity.Name,
			),
		)
	}

	if len(issues) == 0 {
		return nil
	}
	return &ValidationError{
		Entity: entity.Name,
		Issues: issues,
	}
}

// conditionAttributes lists every leaf attribute of c (a local walk: metadata cannot import the
// workflow package, which imports metadata).
func conditionAttributes(c permission.PolicyCondition) []string {
	switch {
	case c.All != nil:
		var out []string
		for _, inner := range c.All {
			out = append(out, conditionAttributes(inner)...)
		}
		return out
	case c.Any != nil:
		var out []string
		for _, inner := range c.Any {
			out = append(out, conditionAttributes(inner)...)
		}
		return out
	default:
		return []string{c.Attribute}
	}
}

func isActionName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// isScopeTypeName: the identifier a scope type is stored and compared as.
func isScopeTypeName(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
