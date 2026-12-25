package metadata

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func f(name string, kind FieldKind) EntityField {
	return EntityField{
		Name:  name,
		Label: name,
		Kind:  kind,
	}
}

func ent(name string, tableName string, fields []EntityField) EntityDefinition {
	return EntityDefinition{
		Name:      name,
		Label:     name,
		TableName: tableName,
		Fields:    fields,
	}
}

func validEntity(fields ...EntityField) EntityDefinition {
	return ent("crm.customers", "entities.crm_customers", fields)
}

func u32Ptr(v uint32) *uint32   { return &v }
func f64Ptr(v float64) *float64 { return &v }

func mustHaveIssueContaining(t *testing.T, err error, substr string) {
	t.Helper()
	var ve *ValidationError
	ok := errors.As(err, &ve)
	require.True(t, ok, "expected *ValidationError, got %T (%v)", err, err)
	for _, issue := range ve.Issues {
		if strings.Contains(issue, substr) {
			return
		}
	}
	require.FailNow(t, fmt.Sprintf("expected an issue containing %q, got %v", substr, ve.Issues))
}

func TestValidEntityPasses(t *testing.T) {
	require.NoError(t, Validate(validEntity(f("name", KindString))), "unexpected error")
}

func TestGenericRecordsTableIsNoLongerAValidTableName(t *testing.T) {
	e := ent("crm.customers", "records", nil)
	err := Validate(e)
	require.Error(t, err, "expected rejection")
}

func TestDuplicateFieldNameIsRejected(t *testing.T) {
	err := Validate(validEntity(f("name", KindString), f("name", KindNumber)))
	mustHaveIssueContaining(t, err, "duplicate field name")
}

func TestFieldNameWithUnsafeCharactersIsRejected(t *testing.T) {
	err := Validate(validEntity(f("bad-name", KindString)))
	mustHaveIssueContaining(t, err, "must match")
}

func TestFieldNameWithUnderscoreAndDigitsIsAllowed(t *testing.T) {
	require.NoError(t, Validate(validEntity(f("field_2", KindString))), "unexpected error")
}

func TestEnumWithoutValuesIsRejected(t *testing.T) {
	err := Validate(validEntity(f("status", KindEnum)))
	mustHaveIssueContaining(t, err, "declares no enumValues")
}

func TestMinMaxOnANonNumericFieldIsRejected(t *testing.T) {
	field := f("name", KindString)
	field.Min = f64Ptr(1)
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "declares min/max")
}

func TestMinGreaterThanMaxIsRejected(t *testing.T) {
	field := f("amount", KindNumber)
	field.Min = f64Ptr(10)
	field.Max = f64Ptr(5)
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "greater than max")
}

func TestMinMaxOnANumericFieldPasses(t *testing.T) {
	field := f("amount", KindNumber)
	field.Min = f64Ptr(1)
	field.Max = f64Ptr(10)
	require.NoError(t, Validate(validEntity(field)), "unexpected error")
}

func TestMinLengthMaxLengthOnANonStringFieldIsRejected(t *testing.T) {
	field := f("amount", KindNumber)
	field.MinLength = u32Ptr(1)
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "declares minLength/maxLength")
}

func TestMinLengthGreaterThanMaxLengthIsRejected(t *testing.T) {
	field := f("name", KindString)
	field.MinLength = u32Ptr(10)
	field.MaxLength = u32Ptr(5)
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "greater than maxLength")
}

func TestListViewUnknownFieldIsRejected(t *testing.T) {
	e := validEntity(f("name", KindString))
	e.ListViews = []EntityListView{
		{Name: "all", Label: "All", Fields: []string{"ghost"}, Filters: []string{}, MaxLimit: 50},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "unknown field")
}

func TestListViewImplicitSystemFieldIsAllowed(t *testing.T) {
	e := validEntity(f("name", KindString))
	e.ListViews = []EntityListView{
		{
			Name:     "all",
			Label:    "All",
			Fields:   []string{"name", "createdAt", "updatedAt"},
			Filters:  []string{},
			MaxLimit: 50,
		},
	}
	require.NoError(t, Validate(e), "unexpected error")
}

func TestHashIsDeterministicAndOrderIndependentAcrossCalls(t *testing.T) {
	e := validEntity(f("name", KindString))
	h1, err1 := Hash(e)
	h2, err2 := Hash(e)
	require.NoError(t, err1, "errors: %v %v", err1, err2)
	require.NoError(t, err2, "errors: %v", err1)
	require.Equal(t, h2, h1, "hash not deterministic: %s != %s", h1, h2)
}

func TestHashChangesWhenShapeChanges(t *testing.T) {
	e1 := validEntity(f("name", KindString))
	e2 := validEntity(f("name", KindString), f("age", KindNumber))
	h1, _ := Hash(e1)
	h2, _ := Hash(e2)
	require.NotEqual(t, h2, h1, "expected hash to change when shape changes")
}

func statusField(values ...string) EntityField {
	field := f("status", KindEnum)
	field.EnumValues = values
	return field
}

func TestTransitionToStateNotInEnumValuesIsRejected(t *testing.T) {
	e := validEntity(statusField("open", "closed"))
	e.Workflow = &EntityWorkflow{
		StateField:     "status",
		InitialState:   "open",
		TerminalStates: []string{"closed"},
		Transitions: []WorkflowTransition{
			{Action: "close", From: "open", To: "archived", Label: "Close"},
		},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "to-state")
}

func TestWorkflowInitialStateNotInEnumValuesIsRejected(t *testing.T) {
	e := validEntity(statusField("open", "closed"))
	e.Workflow = &EntityWorkflow{
		StateField:     "status",
		InitialState:   "unknown",
		TerminalStates: []string{"closed"},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "initialState")
}

func TestWorkflowStatesMatchingEnumValuesPass(t *testing.T) {
	e := validEntity(statusField("open", "closed"))
	e.Workflow = &EntityWorkflow{
		StateField:     "status",
		InitialState:   "open",
		TerminalStates: []string{"closed"},
		Transitions: []WorkflowTransition{
			{Action: "close", From: "open", To: "closed", Label: "Close"},
		},
	}
	require.NoError(t, Validate(e), "unexpected error")
}

func TestHashChangesWhenOnlyATransitionGuardChanges(t *testing.T) {
	e1 := validEntity(statusField("open", "closed"))
	e1.Workflow = &EntityWorkflow{
		StateField:     "status",
		InitialState:   "open",
		TerminalStates: []string{"closed"},
		Transitions: []WorkflowTransition{
			{Action: "close", From: "open", To: "closed", Label: "Close"},
		},
	}
	e2 := validEntity(statusField("open", "closed"))
	guard := permission.AttributeCondition(
		"status",
		permission.OpEq,
		permission.LiteralValue(json.RawMessage(`"open"`)),
	)
	e2.Workflow = &EntityWorkflow{
		StateField:     "status",
		InitialState:   "open",
		TerminalStates: []string{"closed"},
		Transitions: []WorkflowTransition{{
			Action: "close", From: "open", To: "closed", Label: "Close",
			Guard: &guard,
		}},
	}
	h1, _ := Hash(e1)
	h2, _ := Hash(e2)
	require.NotEqual(t, h2, h1, "expected hash to change when a transition's guard changes")
}

func TestValidComputedFieldPasses(t *testing.T) {
	full := f("fullName", KindString)
	full.Computed = &ComputedSpec{
		Expression: "{firstName} {lastName}",
		DependsOn:  []string{"firstName", "lastName"},
	}
	require.NoError(
		t,
		Validate(validEntity(f("firstName", KindString), f("lastName", KindString), full)),
		"unexpected error",
	)
}

func TestComputedFieldMustBeStringKind(t *testing.T) {
	field := f("total", KindNumber)
	field.Computed = &ComputedSpec{
		Expression: "",
		DependsOn:  []string{},
	}
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "not string")
}

func TestComputedFieldCannotBeRequired(t *testing.T) {
	field := f("fullName", KindString)
	field.Required = boolPtr(true)
	field.Computed = &ComputedSpec{
		Expression: "",
		DependsOn:  []string{},
	}
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "required")
}

func TestComputedFieldCannotBeSearchableOrSortable(t *testing.T) {
	field := f("fullName", KindString)
	field.Searchable = boolPtr(true)
	field.Computed = &ComputedSpec{
		Expression: "",
		DependsOn:  []string{},
	}
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "searchable/sortable")
}

func TestComputedFieldDependsOnUnknownFieldIsRejected(t *testing.T) {
	field := f("fullName", KindString)
	field.Computed = &ComputedSpec{
		Expression: "{ghost}",
		DependsOn:  []string{"ghost"},
	}
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "unknown field")
}

func TestComputedFieldDependsOnItselfIsRejected(t *testing.T) {
	field := f("fullName", KindString)
	field.Computed = &ComputedSpec{
		Expression: "{fullName}",
		DependsOn:  []string{"fullName"},
	}
	err := Validate(validEntity(field))
	mustHaveIssueContaining(t, err, "referencing itself")
}

func TestComputedFieldDependsOnAnotherComputedFieldIsRejected(t *testing.T) {
	base := f("base", KindString)
	base.Computed = &ComputedSpec{
		Expression: "x",
		DependsOn:  []string{},
	}
	chained := f("chained", KindString)
	chained.Computed = &ComputedSpec{
		Expression: "{base}",
		DependsOn:  []string{"base"},
	}
	err := Validate(validEntity(base, chained))
	mustHaveIssueContaining(t, err, "chaining computed fields")
}

func TestComputedFieldExpressionTokenMissingFromDependsOnIsRejected(t *testing.T) {
	field := f("fullName", KindString)
	field.Computed = &ComputedSpec{
		Expression: "{firstName}",
		DependsOn:  []string{},
	}
	err := Validate(validEntity(f("firstName", KindString), field))
	mustHaveIssueContaining(t, err, "not listed in dependsOn")
}

func TestCompositeUniqueConstraintOverExistingFieldsPasses(t *testing.T) {
	e := validEntity(f("type", KindString), f("value", KindString))
	e.UniqueConstraints = []EntityUniqueConstraint{{Fields: []string{"type", "value"}}}
	require.NoError(t, Validate(e), "unexpected error")
}

func TestCompositeUniqueConstraintWithOneFieldIsRejected(t *testing.T) {
	e := validEntity(f("type", KindString))
	e.UniqueConstraints = []EntityUniqueConstraint{{Fields: []string{"type"}}}
	err := Validate(e)
	mustHaveIssueContaining(t, err, ">= 2 fields")
}

func TestCompositeUniqueConstraintReferencingUnknownFieldIsRejected(t *testing.T) {
	e := validEntity(f("type", KindString), f("value", KindString))
	e.UniqueConstraints = []EntityUniqueConstraint{{Fields: []string{"type", "ghost"}}}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "unknown field")
}

func TestCompositeUniqueConstraintWithARepeatedFieldIsRejected(t *testing.T) {
	e := validEntity(f("type", KindString), f("value", KindString))
	e.UniqueConstraints = []EntityUniqueConstraint{{Fields: []string{"type", "type"}}}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "more than once")
}

func TestDuplicateCompositeUniqueConstraintFieldSetIsRejectedRegardlessOfOrder(t *testing.T) {
	e := validEntity(f("type", KindString), f("value", KindString))
	e.UniqueConstraints = []EntityUniqueConstraint{
		{Fields: []string{"type", "value"}},
		{Fields: []string{"value", "type"}},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "same field set")
}

func TestAuditRedactedFieldsOverExistingFieldsPasses(t *testing.T) {
	e := validEntity(f("secret", KindString))
	e.Audit = &EntityAuditConfig{
		Enabled:        true,
		RedactedFields: []string{"secret"},
	}
	require.NoError(t, Validate(e), "unexpected error")
}

func TestAuditRedactedFieldsReferencingAnUnknownFieldIsRejected(t *testing.T) {
	e := validEntity(f("name", KindString))
	e.Audit = &EntityAuditConfig{
		Enabled:        true,
		RedactedFields: []string{"ghost"},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "unknown field")
}

func TestAuditRedactedFieldsListingTheSameFieldTwiceIsRejected(t *testing.T) {
	e := validEntity(f("secret", KindString))
	e.Audit = &EntityAuditConfig{
		Enabled:        true,
		RedactedFields: []string{"secret", "secret"},
	}
	err := Validate(e)
	mustHaveIssueContaining(t, err, "more than once")
}

func workflowEntity(transitions ...WorkflowTransition) EntityDefinition {
	e := validEntity(f("status", KindString))
	e.Workflow = &EntityWorkflow{
		StateField:   "status",
		InitialState: "draft",
		Transitions:  transitions,
	}
	return e
}

func TestWorkflowAttributeMustNameAKnownAction(t *testing.T) {
	ok := permission.AttributeCondition(
		"$workflow.actors.submit",
		permission.OpNeq,
		permission.FromContextValue("userId"),
	)
	err := Validate(workflowEntity(
		WorkflowTransition{
			Action: "submit",
			From:   "draft",
			To:     "pending",
			Label:  "s",
		},
		WorkflowTransition{
			Action: "approve",
			From:   "pending",
			To:     "done",
			Label:  "a",
			Guard:  &ok,
		},
	))
	require.NoError(t, err, "a known action should validate")

	unknown := permission.AttributeCondition(
		"$workflow.actors.review",
		permission.OpNeq,
		permission.FromContextValue("userId"),
	)
	err = Validate(workflowEntity(WorkflowTransition{
		Action: "approve",
		From:   "pending",
		To:     "done",
		Label:  "a",
		Guard:  &unknown,
	}))
	mustHaveIssueContaining(t, err, `unknown workflow action "review"`)

	badShape := permission.AttributeCondition(
		"$workflow.history",
		permission.OpEq,
		permission.FromContextValue("userId"),
	)
	err = Validate(workflowEntity(WorkflowTransition{
		Action:    "approve",
		From:      "pending",
		To:        "done",
		Label:     "a",
		Validator: &badShape,
	}))
	mustHaveIssueContaining(t, err, "only $workflow.actors.<action> is supported")
}

func TestMessageWithoutConditionIsRejected(t *testing.T) {
	err := Validate(workflowEntity(WorkflowTransition{
		Action:       "approve",
		From:         "pending",
		To:           "done",
		Label:        "a",
		GuardMessage: "x",
	}))
	mustHaveIssueContaining(t, err, "has guardMessage but no guard")
	err = Validate(workflowEntity(WorkflowTransition{
		Action:           "approve",
		From:             "pending",
		To:               "done",
		Label:            "a",
		ValidatorMessage: "x",
	}))
	mustHaveIssueContaining(t, err, "has validatorMessage but no validator")
}

func TestValidateActions(t *testing.T) {
	base := func(actions ...EntityAction) EntityDefinition {
		return EntityDefinition{
			Name:      "shop.orders",
			Label:     "Orders",
			TableName: "shop.orders",
			Actions:   actions,
			Fields:    []EntityField{NewField("name", "Name", KindString)},
		}
	}
	assert.NoError(t, Validate(base(EntityAction{
		Name:     "verifyDns",
		Scope:    ActionScopeRecord,
		Requires: "update",
	}, EntityAction{
		Name:      "sweep",
		Scope:     ActionScopeEntity,
		AnyMember: true,
	})))
	// An action that says nothing about who may run it is refused: it used to be open to everybody.
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "sweep",
		Scope: ActionScopeEntity,
	})), "who may run it")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:      "sweep",
		Scope:     ActionScopeEntity,
		AnyMember: true,
		Requires:  "read",
	})), "together with")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:      "sweep",
		Scope:     ActionScopeEntity,
		AnyMember: true,
		Roles:     []string{"analyst"},
	})), "together with")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "Bad",
		Scope: ActionScopeRecord,
	})), "must match")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "x",
		Scope: "weird",
	})), "scope")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "x",
		Scope: ActionScopeRecord,
	}, EntityAction{
		Name:  "x",
		Scope: ActionScopeEntity,
	})), "duplicate action")
	assert.NoError(t, Validate(base(EntityAction{
		Name:     "probe",
		Scope:    ActionScopeEntity,
		Requires: "create",
	})))
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:     "probe",
		Scope:    ActionScopeEntity,
		Requires: "execute",
	})), "requires")
	assert.NoError(t, Validate(base(EntityAction{
		Name:  "probe",
		Scope: ActionScopeEntity,
		Roles: []string{"analyst", "developer"},
	})))
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "probe",
		Scope: ActionScopeEntity,
		Roles: []string{""},
	})), "empty role")
	assert.ErrorContains(t, Validate(base(EntityAction{
		Name:  "probe",
		Scope: ActionScopeEntity,
		Roles: []string{"analyst", "analyst"},
	})), "twice")
}

func TestScopesValidation(t *testing.T) {
	withScopes := func(scopes ...permission.ScopeBinding) EntityDefinition {
		e := validEntity(f("name", KindString), f("zoneId", KindString), f("groupIds", KindJSON))
		e.Scopes = scopes
		return e
	}
	require.NoError(
		t,
		Validate(
			withScopes(
				Scope("zone", "zoneId"),
				ScopeIn("group", "groupIds"),
				ScopeSelf("customer"),
			),
		),
	)
	mustHaveIssueContaining(t, Validate(withScopes(Scope("Zone", "zoneId"))), "must match")
	mustHaveIssueContaining(
		t,
		Validate(withScopes(Scope("zone", "zoneId"), Scope("zone", "name"))),
		"more than one entry",
	)
	mustHaveIssueContaining(t, Validate(withScopes(Scope("zone", "nope"))), "unknown field")
	mustHaveIssueContaining(t, Validate(withScopes(permission.ScopeBinding{
		Type:  "x",
		Field: "id",
		Array: true,
	})), "cannot be a list")
}

func TestTableNameMayBeBareOrSchemaQualified(t *testing.T) {
	for name, valid := range map[string]bool{
		"waf_zones": true, "waf.waf_zones": true,
		"": false, "a.b.c": false, "records": false, "Zones": false, `waf."zones"`: false, "waf.": false, "meta_users": false,
	} {
		err := Validate(ent("test.zones", name, nil))
		if valid {
			require.NoError(t, err, name)
		} else {
			require.ErrorContains(t, err, "tableName", name)
		}
	}
}

func TestIndexesAreChecked(t *testing.T) {
	good := validEntity(f("shop", KindString), f("state", KindString))
	good.Indexes = []EntityIndex{
		{Fields: []string{"-createdAt"}},
		{Fields: []string{"shop", "-createdAt"}},
		{Fields: []string{"shop", "state", "-updatedAt"}},
	}
	require.NoError(t, Validate(good))

	for want, indexes := range map[string][]EntityIndex{
		">= 2 fields":              {{Fields: []string{"shop"}}},
		"unknown field":            {{Fields: []string{"shop", "ghost"}}},
		"field \"shop\" more than": {{Fields: []string{"shop", "-shop"}}},
		"over the same fields":     {{Fields: []string{"shop", "state"}}, {Fields: []string{"shop", "-state"}}},
	} {
		e := validEntity(f("shop", KindString), f("state", KindString))
		e.Indexes = indexes
		mustHaveIssueContaining(t, Validate(e), want)
	}
}
