// Validates directly from EntityField (kind/required/enumValues) rather than a per-entity,
// hand-authored schema. Known simplification vs. a Zod-style schema: this validates JSON *type*
// per FieldKind (string/number/boolean/enum-membership) and numeric range/string-length bounds,
// but not free-form string *formats* (email, UUID shape beyond Reference's own check).
package action

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/metadata"
)

type FieldErrors = map[string][]string

func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func kindMatches(kind metadata.FieldKind, raw json.RawMessage) bool {
	switch kind {
	case metadata.KindID, metadata.KindString, metadata.KindDate, metadata.KindDatetime:
		var s string
		return json.Unmarshal(raw, &s) == nil
	// A Reference field's value must be a syntactically valid UUID — not just any string (a
	// non-UUID, or a non-canonically-rendered UUID, e.g. uppercase hex, would otherwise pass
	// unvalidated; delete()'s reference-integrity guard compares this value against id.String()
	// with plain SQL string equality, so a non-canonical stored value would silently fail to
	// match a real reference).
	case metadata.KindReference:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return false
		}
		_, err := uuid.Parse(s)
		return err == nil
	case metadata.KindNumber, metadata.KindMoney:
		var n float64
		return json.Unmarshal(raw, &n) == nil
	case metadata.KindBoolean:
		var b bool
		return json.Unmarshal(raw, &b) == nil
	case metadata.KindJSON:
		return true
	default: // KindEnum handled separately — needs EnumValues, not just kind
		return false
	}
}

func boolValField(p *bool) bool { return p != nil && *p }

// ValidatePayload validates data against entity.Fields. Returns it unchanged on success for
// every kind except Reference, where the stored value is canonicalized to its lowercase-
// hyphenated uuid.String() form regardless of how the caller rendered it, so every later
// exact-string comparison against a Reference field can rely on a single canonical form having
// been stored. On failure, returns per-field error messages.
func ValidatePayload(entity metadata.EntityDefinition, data Object) (Object, FieldErrors) {
	errs := FieldErrors{}
	result := make(Object, len(data))
	for k, v := range data {
		result[k] = v
	}

	for _, field := range entity.Fields {
		raw, present := data[field.Name]
		hasValue := present && !isJSONNull(raw)

		if boolValField(field.Required) && !hasValue {
			errs[field.Name] = append(errs[field.Name], "required")
			continue
		}
		if !hasValue {
			continue
		}

		if !validValue(field, raw) {
			errs[field.Name] = append(errs[field.Name], errcode.InvalidType)
			continue
		}
		if field.Kind == metadata.KindReference {
			result[field.Name] = canonicalReference(raw)
		}
		if broken := brokenBounds(field, raw); len(broken) > 0 {
			errs[field.Name] = append(errs[field.Name], broken...)
		}
	}

	if len(errs) == 0 {
		return result, nil
	}
	return nil, errs
}

func validValue(field metadata.EntityField, raw json.RawMessage) bool {
	switch {
	case field.Kind == metadata.KindEnum:
		var s string
		return json.Unmarshal(raw, &s) == nil && slices.Contains(field.EnumValues, s)
	case field.Widget != nil && field.Widget.IsArrayWidget():
		return stringArrayAllowed(raw, field)
	default:
		return kindMatches(field.Kind, raw)
	}
}

// canonicalReference rewrites a reference already known to be a uuid in its one stored form.
func canonicalReference(raw json.RawMessage) json.RawMessage {
	var s string
	_ = json.Unmarshal(raw, &s)
	u, _ := uuid.Parse(s)
	canonical, _ := json.Marshal(u.String())
	return canonical
}

// brokenBounds lists the limits the value breaks. metadata.Validate rejects a limit on a kind it
// does not apply to, so only the pair matching the field's kind is ever set.
func brokenBounds(field metadata.EntityField, raw json.RawMessage) []string {
	switch field.Kind {
	case metadata.KindNumber, metadata.KindMoney:
		var n float64
		if json.Unmarshal(raw, &n) != nil {
			return nil
		}
		return outside(n, field.Min, field.Max, "min", "max")
	case metadata.KindString:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		length := uint32(utf8.RuneCountInString(s))
		return outside(length, field.MinLength, field.MaxLength, "min_length", "max_length")
	}
	return nil
}

func outside[T float64 | uint32](v T, low, high *T, below, above string) []string {
	var out []string
	if low != nil && v < *low {
		out = append(out, below)
	}
	if high != nil && v > *high {
		out = append(out, above)
	}
	return out
}

// stringArrayAllowed: a multi-value field's value is a JSON array of strings; for the widgets
// that pick from a fixed set (multiselect, checkboxGroup) every item must be one of enumValues.
func stringArrayAllowed(raw json.RawMessage, field metadata.EntityField) bool {
	var items []string
	if json.Unmarshal(raw, &items) != nil {
		return false
	}
	if *field.Widget == metadata.WidgetTags {
		return true
	}
	for _, it := range items {
		if !slices.Contains(field.EnumValues, it) {
			return false
		}
	}
	return true
}
