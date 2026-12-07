package metadata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	if name == "" || !isASCIILower(name[0]) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isASCIIAlnum(name[i]) {
			return false
		}
	}
	return true
}

// isScopeTypeName: the identifier a scope type is stored and compared as.
func isScopeTypeName(s string) bool {
	return isSafeIdentSegment(s)
}
