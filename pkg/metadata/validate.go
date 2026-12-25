// What a declaration must satisfy before it can be registered: one method per part of it.

package metadata

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/metap-org/metap/pkg/permission"
)

// validation collects every problem of one declaration, in the order the parts are checked.
type validation struct {
	entity EntityDefinition
	fields map[string]bool
	issues []string
}

func (v *validation) add(format string, args ...any) {
	v.issues = append(v.issues, fmt.Sprintf(format, args...))
}

// declared is true for a field of the entity; known also takes the columns every row has.
func (v *validation) declared(name string) bool { return v.fields[name] }

func (v *validation) known(name string) bool {
	return v.fields[name] || implicitSystemFields[name]
}

// Validate reports everything wrong with an entity declaration as one *ValidationError.
func Validate(entity EntityDefinition) error {
	v := &validation{
		entity: entity,
		fields: map[string]bool{},
	}
	for _, field := range entity.Fields {
		v.field(field)
	}
	v.computedFields()
	for _, listView := range entity.ListViews {
		v.listView(listView)
	}
	if entity.Workflow != nil {
		v.workflow(entity.Workflow)
	}
	v.tableName()
	v.systemFields()
	v.actions()
	v.scopes()
	v.uniqueConstraints()
	v.indexes()
	if entity.Audit != nil {
		v.audit(entity.Audit)
	}
	v.entityName()

	if len(v.issues) == 0 {
		return nil
	}
	return &ValidationError{
		Entity: entity.Name,
		Issues: v.issues,
	}
}

func (v *validation) field(field EntityField) {
	if v.fields[field.Name] {
		v.add("duplicate field name %q", field.Name)
	}
	v.fields[field.Name] = true

	if !isSafeFieldName(field.Name) {
		v.add("field name %q must match ^[A-Za-z][A-Za-z0-9_]*$", field.Name)
	}
	if field.Kind == KindEnum && len(field.EnumValues) == 0 {
		v.add("field %q is kind \"enum\" but declares no enumValues", field.Name)
	}
	if field.Widget != nil {
		v.widget(field, *field.Widget)
	}
	if field.Kind == KindReference && field.RefEntity == nil {
		v.add("field %q is kind \"reference\" but declares no refEntity", field.Name)
	}
	v.numberBounds(field)
	v.lengthBounds(field)
}

func (v *validation) widget(field EntityField, widget FieldWidget) {
	allowed, known := widgetKinds[widget]
	needsValues := widget == WidgetMultiSelect || widget == WidgetCheckboxGroup
	switch {
	case !known:
		v.add("field %q declares unknown widget %q", field.Name, widget)
	case !slices.Contains(allowed, field.Kind):
		v.add(
			"field %q is kind %q, which widget %q does not support",
			field.Name,
			field.Kind,
			widget,
		)
	case needsValues && len(field.EnumValues) == 0:
		v.add("field %q uses widget %q but declares no enumValues", field.Name, widget)
	}
}

func (v *validation) numberBounds(field EntityField) {
	isNumeric := field.Kind == KindNumber || field.Kind == KindMoney
	if !isNumeric && (field.Min != nil || field.Max != nil) {
		v.add("field %q declares min/max but is kind %q, not number/money", field.Name, field.Kind)
	}
	if field.Min != nil && field.Max != nil && *field.Min > *field.Max {
		v.add("field %q has min (%v) greater than max (%v)", field.Name, *field.Min, *field.Max)
	}
}

func (v *validation) lengthBounds(field EntityField) {
	if field.Kind != KindString && (field.MinLength != nil || field.MaxLength != nil) {
		v.add(
			"field %q declares minLength/maxLength but is kind %q, not string",
			field.Name,
			field.Kind,
		)
	}
	if field.MinLength != nil && field.MaxLength != nil && *field.MinLength > *field.MaxLength {
		v.add(
			"field %q has minLength (%v) greater than maxLength (%v)",
			field.Name,
			*field.MinLength,
			*field.MaxLength,
		)
	}
}

func (v *validation) computedFields() {
	computed := map[string]bool{}
	for _, f := range v.entity.Fields {
		if f.Computed != nil {
			computed[f.Name] = true
		}
	}
	for _, field := range v.entity.Fields {
		if field.Computed != nil {
			v.computedShape(field)
			v.computedDependencies(field, computed)
		}
	}
}

func (v *validation) computedShape(field EntityField) {
	if field.Kind != KindString {
		v.add(
			"field %q declares computed but is kind %q, not string (v1 only supports string template expressions)",
			field.Name,
			field.Kind,
		)
	}
	if boolVal(field.Required) {
		v.add(
			"field %q declares computed and required — the server always overwrites a computed field's value, required makes no sense here",
			field.Name,
		)
	}
	if boolVal(field.Searchable) || boolVal(field.Sortable) {
		v.add(
			"field %q declares computed and searchable/sortable — not supported in v1, there is no materialize step yet",
			field.Name,
		)
	}
}

func (v *validation) computedDependencies(field EntityField, computed map[string]bool) {
	listed := map[string]bool{}
	for _, dep := range field.Computed.DependsOn {
		listed[dep] = true
		switch {
		case dep == field.Name:
			v.add("field %q has computed.dependsOn referencing itself", field.Name)
		case computed[dep]:
			v.add(
				"field %q has computed.dependsOn referencing another computed field %q — chaining computed fields is not supported in v1",
				field.Name,
				dep,
			)
		case !v.declared(dep):
			v.add("field %q has computed.dependsOn referencing unknown field %q", field.Name, dep)
		}
	}
	for _, token := range ExpressionTokens(field.Computed.Expression) {
		if !listed[token] {
			v.add(
				"field %q has computed.expression referencing \"{%s}\" which is not listed in dependsOn",
				field.Name,
				token,
			)
		}
	}
}

func (v *validation) listView(view EntityListView) {
	for _, name := range view.Fields {
		if !v.known(name) {
			v.add("listView %q references unknown field %q", view.Name, name)
		}
	}
	for _, name := range view.Filters {
		if !v.known(name) {
			v.add("listView %q filters on unknown field %q", view.Name, name)
		}
	}
	if view.DefaultSort != nil {
		if name := strings.TrimPrefix(*view.DefaultSort, "-"); !v.known(name) {
			v.add("listView %q defaultSort references unknown field %q", view.Name, name)
		}
	}
}

func (v *validation) workflow(workflow *EntityWorkflow) {
	if !v.declared(workflow.StateField) {
		v.add("workflow.stateField %q is not a declared field", workflow.StateField)
	}
	if workflow.InitialState == "" {
		v.add("workflow.initialState must be a non-empty string")
	}
	for _, state := range workflow.TerminalStates {
		if state == "" {
			v.add("workflow.terminalStates contains an empty string")
		}
	}

	actions := map[string]bool{}
	for _, transition := range workflow.Transitions {
		actions[transition.Action] = true
	}
	seen := map[string]bool{}
	for _, transition := range workflow.Transitions {
		v.transitionConditions(transition, actions)
		v.transition(workflow, transition, seen)
	}
	v.workflowStates(workflow)
}

// transitionConditions checks the messages and the $workflow. attributes of guard and validator.
func (v *validation) transitionConditions(t WorkflowTransition, actions map[string]bool) {
	if t.GuardMessage != "" && t.Guard == nil {
		v.add("transition %q has guardMessage but no guard", t.Action)
	}
	if t.ValidatorMessage != "" && t.Validator == nil {
		v.add("transition %q has validatorMessage but no validator", t.Action)
	}
	for _, condition := range []*permission.PolicyCondition{t.Guard, t.Validator} {
		if condition == nil {
			continue
		}
		for _, attribute := range conditionAttributes(*condition) {
			v.workflowAttribute(t.Action, attribute, actions)
		}
	}
}

func (v *validation) workflowAttribute(transition, attribute string, actions map[string]bool) {
	rest, ok := strings.CutPrefix(attribute, permission.WorkflowAttributePrefix)
	if !ok {
		return
	}
	action, ok := strings.CutPrefix(rest, "actors.")
	switch {
	case !ok || action == "" || strings.Contains(action, "."):
		v.add(
			"transition %q condition attribute %q: only %sactors.<action> is supported",
			transition,
			attribute,
			permission.WorkflowAttributePrefix,
		)
	case !actions[action]:
		v.add(
			"transition %q condition attribute %q references unknown workflow action %q",
			transition,
			attribute,
			action,
		)
	}
}

func (v *validation) transition(
	workflow *EntityWorkflow,
	t WorkflowTransition,
	seen map[string]bool,
) {
	if t.From == "" || t.To == "" || t.Action == "" {
		v.add(
			"workflow transition is missing from/to/action: {\"from\":%q,\"to\":%q,\"action\":%q}",
			t.From,
			t.To,
			t.Action,
		)
		return
	}
	key := t.From + "::" + t.Action
	if seen[key] {
		v.add("duplicate transition action %q from state %q", t.Action, t.From)
	}
	seen[key] = true

	for name := range t.SetFields {
		switch {
		case name == workflow.StateField:
			v.add(
				"transition %q setFields sets %q, which is stateField — use `to` instead",
				t.Action,
				name,
			)
		case !v.known(name):
			v.add("transition %q setFields references unknown field %q", t.Action, name)
		}
	}
}

// workflowStates checks every state name against the state field's enum values, when it has them.
func (v *validation) workflowStates(workflow *EntityWorkflow) {
	var values []string
	for _, f := range v.entity.Fields {
		if f.Name == workflow.StateField && f.Kind == KindEnum {
			values = f.EnumValues
			break
		}
	}
	if values == nil {
		return
	}
	field := workflow.StateField
	if s := workflow.InitialState; s != "" && !slices.Contains(values, s) {
		v.add("workflow.initialState %q is not one of stateField %q's enumValues", s, field)
	}
	for _, s := range workflow.TerminalStates {
		if s != "" && !slices.Contains(values, s) {
			v.add(
				"workflow.terminalStates contains %q, not one of stateField %q's enumValues",
				s,
				field,
			)
		}
	}
	for _, t := range workflow.Transitions {
		if t.From != "" && t.To != "" {
			v.transitionStates(t, field, values)
		}
	}
}

// tableName accepts "schema.table", or a bare "table" in the connection's current schema.
func (v *validation) tableName() {
	name := v.entity.TableName
	segments := strings.Split(name, ".")
	if len(segments) > 2 || !safeSegments(segments) {
		v.add("tableName %q must be ^[a-z][a-z0-9_]*$, optionally schema-qualified", name)
	}
	if name == removedSharedTable {
		v.add(
			"tableName %q was the shared table of every entity, which is gone: each entity has its own",
			name,
		)
	}
	if len(segments) == 1 && strings.HasPrefix(name, platformTablePrefix) {
		v.add(
			"tableName %q takes the %q prefix of the platform's own tables",
			name,
			platformTablePrefix,
		)
	}
}

func safeSegments(segments []string) bool {
	return !slices.ContainsFunc(segments, func(s string) bool { return !isSafeIdentSegment(s) })
}

func (v *validation) systemFields() {
	for _, field := range v.entity.Fields {
		if !boolVal(field.System) {
			continue
		}
		if boolVal(field.Required) {
			v.add("system field %q cannot be required: users never write it", field.Name)
		}
		if field.Computed != nil {
			v.add("field %q cannot be both system and computed", field.Name)
		}
		if v.entity.Workflow != nil && v.entity.Workflow.StateField == field.Name {
			v.add("workflow state field %q cannot be a system field", field.Name)
		}
	}
}

func (v *validation) actions() {
	seen := map[string]bool{}
	for _, action := range v.entity.Actions {
		if !isActionName(action.Name) {
			v.add("action name %q must match ^[a-z][A-Za-z0-9]*$", action.Name)
		}
		if seen[action.Name] {
			v.add("duplicate action name %q", action.Name)
		}
		seen[action.Name] = true
		if action.Scope != ActionScopeRecord && action.Scope != ActionScopeEntity {
			v.add("action %q scope %q must be \"record\" or \"entity\"", action.Name, action.Scope)
		}
		v.actionAccess(action)
	}
}

// actionAccess checks that the action says, once, who may run it.
func (v *validation) actionAccess(action EntityAction) {
	if action.Requires != "" && !slices.Contains(ActionRequirements, action.Requires) {
		v.add(
			"action %q requires %q, which is not one of %v",
			action.Name,
			action.Requires,
			ActionRequirements,
		)
	}
	switch declared := action.Requires != "" || len(action.Roles) > 0; {
	case !declared && !action.AnyMember:
		v.add(
			"action %q does not say who may run it: set requires, roles or anyMember",
			action.Name,
		)
	case declared && action.AnyMember:
		v.add("action %q sets anyMember together with requires or roles", action.Name)
	}
	seen := map[string]bool{}
	for _, role := range action.Roles {
		if role == "" {
			v.add("action %q lists an empty role", action.Name)
		}
		if seen[role] {
			v.add("action %q lists role %q twice", action.Name, role)
		}
		seen[role] = true
	}
}

func (v *validation) scopes() {
	seen := map[string]bool{}
	for _, scope := range v.entity.Scopes {
		switch {
		case !isScopeTypeName(scope.Type):
			v.add("scopes entry type %q must match ^[a-z][a-z0-9_]*$", scope.Type)
		case seen[scope.Type]:
			v.add("scopes has more than one entry for type %q", scope.Type)
		}
		seen[scope.Type] = true
		if scope.Field != "id" && !v.declared(scope.Field) {
			v.add(
				"scopes entry %q references unknown field %q (use \"id\" for the record itself)",
				scope.Type,
				scope.Field,
			)
		}
		if scope.Field == "id" && scope.Array {
			v.add("scopes entry %q: the record id cannot be a list", scope.Type)
		}
		if scope.Key && (scope.Field == "id" || scope.Array) {
			v.add("scopes entry %q: only a field with one scope id can be a key", scope.Type)
		}
	}
}

func (v *validation) uniqueConstraints() {
	seen := map[string]bool{}
	for _, constraint := range v.entity.UniqueConstraints {
		if len(constraint.Fields) < 2 {
			v.add(
				"uniqueConstraints entry %v needs >= 2 fields — a single field belongs on that field's own \"unique\" flag instead",
				constraint.Fields,
			)
			continue
		}
		v.constraintFields(constraint.Fields)
		sorted := append([]string{}, constraint.Fields...)
		sort.Strings(sorted)
		key := strings.Join(sorted, "\x00")
		if seen[key] {
			v.add(
				"uniqueConstraints has more than one entry over the same field set %v",
				constraint.Fields,
			)
		}
		seen[key] = true
	}
}

func (v *validation) indexes() {
	seen := map[string]bool{}
	for _, index := range v.entity.Indexes {
		if len(index.Fields) == 0 || len(index.Fields) == 1 && !recordTime(index.Fields[0]) {
			v.add(
				"indexes entry %v needs >= 2 fields — a single field is \"indexed\" or \"sortable\" itself",
				index.Fields,
			)
			continue
		}
		names := make([]string, len(index.Fields))
		inIndex := map[string]bool{}
		for i, entry := range index.Fields {
			name, _ := IndexField(entry)
			if !recordTime(name) && !v.declared(name) {
				v.add("indexes entry %v references unknown field %q", index.Fields, name)
			}
			if inIndex[name] {
				v.add("indexes entry %v lists field %q more than once", index.Fields, name)
			}
			inIndex[name] = true
			names[i] = name
		}
		key := strings.Join(names, "\x00")
		if seen[key] {
			v.add("indexes has more than one entry over the same fields %v", index.Fields)
		}
		seen[key] = true
	}
}

// recordTime: entry names one of the times that every record has without declaring them.
func recordTime(entry string) bool {
	name, _ := IndexField(entry)
	return name == "createdAt" || name == "updatedAt"
}

func (v *validation) constraintFields(fields []string) {
	seen := map[string]bool{}
	for _, name := range fields {
		if !v.declared(name) {
			v.add("uniqueConstraints entry %v references unknown field %q", fields, name)
		}
		if seen[name] {
			v.add("uniqueConstraints entry %v lists field %q more than once", fields, name)
		}
		seen[name] = true
	}
}

func (v *validation) audit(audit *EntityAuditConfig) {
	seen := map[string]bool{}
	for _, name := range audit.RedactedFields {
		if !v.declared(name) {
			v.add("audit.redactedFields references unknown field %q", name)
		}
		if seen[name] {
			v.add("audit.redactedFields lists field %q more than once", name)
		}
		seen[name] = true
	}
	if audit.Parent != "" && v.entity.AuditParentEntity() == "" {
		v.add("audit.parent %q must name a reference field with refEntity", audit.Parent)
	}
}

func (v *validation) entityName() {
	name := v.entity.Name
	if !strings.Contains(name, ".") || !safeSegments(strings.Split(name, ".")) {
		v.add("entity name %q must be a dotted ^[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)+$ name", name)
	}
}

func (v *validation) transitionStates(t WorkflowTransition, field string, values []string) {
	if !slices.Contains(values, t.From) {
		v.add(
			"workflow transition %q has from-state %q, not one of stateField %q's enumValues",
			t.Action,
			t.From,
			field,
		)
	}
	if !slices.Contains(values, t.To) {
		v.add(
			"workflow transition %q has to-state %q, not one of stateField %q's enumValues",
			t.Action,
			t.To,
			field,
		)
	}
}
