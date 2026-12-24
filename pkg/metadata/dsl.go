package metadata

import "github.com/metap-org/metap/pkg/permission"

// Entity-declaration DSL. Every service used to carry its own copy of field/enumField/refField/
// boolPtr/strPtr with a different argument order; declare fields with these instead:
//
//	metadata.NewField("title", "Title", metadata.KindString).Require().Index()
//	metadata.EnumField("status", "Status", "open", "closed").Require()
//	metadata.RefField("zoneId", "Zone", "waf.zones", "hostname").Require().Index()
//
// Each modifier returns a copy, so a base field can be reused and tweaked safely.

// Ptr returns a pointer to v, for the optional (*T) members of the metadata structs.
func Ptr[T any](v T) *T { return &v }

// NewField declares a plain field of the given kind.
func NewField(name, label string, kind FieldKind) EntityField {
	return EntityField{
		Name:  name,
		Label: label,
		Kind:  kind,
	}
}

// EnumField declares an enum field with its allowed values.
func EnumField(name, label string, values ...string) EntityField {
	f := NewField(name, label, KindEnum)
	f.EnumValues = values
	return f
}

// RefField declares a reference to another entity; displayField is the referenced entity's field
// shown in lists and pickers.
func RefField(name, label, refEntity, displayField string) EntityField {
	f := NewField(name, label, KindReference)
	f.RefEntity = Ptr(refEntity)
	f.RefDisplayField = Ptr(displayField)
	return f
}

// SameScope limits a reference to records in the same scope of typ as the referring record: an order
// line of one store cannot name a product of another. Both entities declare the scope, the referenced
// one with ScopeKey, and the referring record's scope field is required. The database enforces it.
func (f EntityField) SameScope(typ string) EntityField {
	f.RefScope = Ptr(typ)
	return f
}

// RefersTo marks a string field as holding the id of a record of refEntity, with no foreign key,
// lookup or related display: a loose link (roadmap 116). `?expand=` resolves it when this service
// serves refEntity (an external entity included); a target served elsewhere cannot be expanded
// here. A link this service checks is a RefField.
func (f EntityField) RefersTo(refEntity string) EntityField {
	f.RefEntity = Ptr(refEntity)
	return f
}

// Require marks the field required.
func (f EntityField) Require() EntityField {
	f.Required = Ptr(true)
	return f
}

// Optional clears a required mark (for a field derived from a required base).
func (f EntityField) Optional() EntityField {
	f.Required = nil
	return f
}

// Index marks the field indexed.
func (f EntityField) Index() EntityField {
	f.Indexed = Ptr(true)
	return f
}

// Sort marks the field sortable.
func (f EntityField) Sort() EntityField {
	f.Sortable = Ptr(true)
	return f
}

// Search marks the field searchable.
func (f EntityField) Search() EntityField {
	f.Searchable = Ptr(true)
	return f
}

// WithWidget picks the input control a generic form renders for the field.
func (f EntityField) WithWidget(w FieldWidget) EntityField {
	f.Widget = &w
	return f
}

// Uniq marks the field unique.
func (f EntityField) Uniq() EntityField {
	f.Unique = Ptr(true)
	return f
}

// SystemOnly marks the field as written by the platform, never by a client payload.
func (f EntityField) SystemOnly() EntityField {
	f.System = Ptr(true)
	return f
}

// Transition declares an unguarded workflow transition.
func Transition(action, from, to, label string) WorkflowTransition {
	return WorkflowTransition{
		Action: action,
		From:   from,
		To:     to,
		Label:  label,
	}
}

// Scope declares that a record of the entity belongs to the scope of typ named by field (see
// EntityDefinition.Scopes). ScopeSelf: the record is the scope itself.
func Scope(typ, field string) permission.ScopeBinding {
	return permission.ScopeBinding{
		Type:  typ,
		Field: field,
	}
}

// ScopeKey is Scope for an entity that records of the same scope refer to with SameScope.
func ScopeKey(typ, field string) permission.ScopeBinding {
	b := Scope(typ, field)
	b.Key = true
	return b
}

// ScopeIn is Scope for a field holding a list of scope ids.
func ScopeIn(typ, field string) permission.ScopeBinding {
	return permission.ScopeBinding{
		Type:  typ,
		Field: field,
		Array: true,
	}
}

// ScopeSelf is Scope for the entity that IS the scope (a Zone in scope "zone").
func ScopeSelf(typ string) permission.ScopeBinding {
	return permission.ScopeBinding{
		Type:  typ,
		Field: "id",
	}
}
