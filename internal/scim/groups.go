package scim

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/metap-org/metap/internal/admin/roles"
	"github.com/metap-org/metap/internal/admin/users"
)

// A SCIM Group is a tenant-wide role: its id is the role's id, its displayName the role's name (the
// key members and policies refer to, which never changes), its members the members holding the role.
// Roles scoped to a resource set are not groups. Creating a group creates an empty role (no
// permissions: an admin grants them), deleting one deletes a role nobody holds; the role rules (names,
// built-in roles, roles in use) are roles.Service's, not reimplemented here.
const GroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"

var groupFilterPattern = regexp.MustCompile(`(?i)^\s*displayName\s+eq\s+"([^"]*)"\s*$`)

// Member is one member of a group as SCIM shows it.
type Member struct {
	Value   string
	Display string
}

// MembersOf is the members of a group from the users holding the role.
func MembersOf(held []*users.User) []Member {
	out := make([]Member, 0, len(held))
	for _, u := range held {
		out = append(out, Member{Value: u.Id, Display: u.Email})
	}
	return out
}

// GroupResource is a role as a SCIM Group.
func GroupResource(r *roles.Role, members []Member) map[string]any {
	list := make([]map[string]any, 0, len(members))
	for _, m := range members {
		list = append(list, map[string]any{
			"value":   m.Value,
			"display": m.Display,
			"$ref":    "/scim/v2/Users/" + m.Value,
		})
	}
	return map[string]any{
		"schemas":     []string{GroupSchema},
		"id":          r.Id,
		"displayName": r.Name,
		"members":     list,
		"meta": map[string]any{
			"resourceType": "Group",
			"created":      r.CreatedAt,
			"lastModified": r.UpdatedAt,
			"location":     "/scim/v2/Groups/" + r.Id,
		},
	}
}

// GroupNameFilter is the name of a `displayName eq "..."` filter (ok false: another shape).
func GroupNameFilter(filter string) (name string, ok bool) {
	m := groupFilterPattern.FindStringSubmatch(filter)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// GroupFilterProblem is the 400 for a group filter of any other shape.
func GroupFilterProblem() *Problem {
	return &Problem{
		Status: http.StatusBadRequest,
		Type:   "invalidFilter",
		Detail: `Only filters of the form displayName eq "value" are supported on groups.`,
	}
}

// GroupBody is what a provider sends to create or replace a group.
type GroupBody struct {
	DisplayName string `json:"displayName"`
	Members     []struct {
		Value string `json:"value"`
	} `json:"members"`
}

// MemberIDs is the member ids the body names, without blanks or repeats, in order.
func (b GroupBody) MemberIDs() []string {
	ids := make([]string, 0, len(b.Members))
	for _, m := range b.Members {
		ids = append(ids, m.Value)
	}
	return dedupe(ids)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// GroupPatch is what a PATCH of a group asks for.
type GroupPatch struct {
	Add    []string
	Remove []string
	// Replace is set when the whole member list is replaced (an empty list removes every member).
	Replace *[]string
	// Names are the displayName values the patch asserts; a group's name cannot change, so each must
	// equal the current one (the caller checks). BadName: a displayName that was not a string.
	Names   []string
	BadName bool
}

var memberPath = regexp.MustCompile(`(?i)^members\s*\[\s*value\s+eq\s+"([^"]*)"\s*\]$`)

// ParseGroupPatch reads the operations: add, remove and replace on `members` (as a list, with a
// `members[value eq "id"]` path, or inside an object without a path). Other attributes are accepted
// and ignored, so a provider that always sends them does not fail every sync. Pure.
func ParseGroupPatch(ops []PatchOp) (GroupPatch, *Problem) {
	var p GroupPatch
	if len(ops) == 0 {
		return p, invalid("`Operations` is required.")
	}
	for _, op := range ops {
		if prob := p.apply(op); prob != nil {
			return p, prob
		}
	}
	return p, nil
}

func (p *GroupPatch) apply(op PatchOp) *Problem {
	kind := strings.ToLower(op.Op)
	switch kind {
	case "add", "replace", "remove":
	default:
		return invalid("Only `add`, `remove` and `replace` operations are supported.")
	}
	if op.Path == "" {
		if kind == "remove" {
			return invalid("A `remove` operation needs a `path`.")
		}
		var attrs map[string]json.RawMessage
		if err := json.Unmarshal(op.Value, &attrs); err != nil {
			return invalid("An operation without `path` needs an object value.")
		}
		for k, v := range attrs {
			if prob := p.set(kind, k, v); prob != nil {
				return prob
			}
		}
		return nil
	}
	return p.set(kind, op.Path, op.Value)
}

func (p *GroupPatch) set(kind, path string, raw json.RawMessage) *Problem {
	if m := memberPath.FindStringSubmatch(path); m != nil {
		if kind != "remove" {
			return invalid("`members[value eq ...]` is only valid in a `remove` operation.")
		}
		p.Remove = append(p.Remove, m[1])
		return nil
	}
	switch strings.ToLower(path) {
	case "displayname":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			p.BadName = true
		} else {
			p.Names = append(p.Names, s)
		}
	case "members":
		ids, prob := memberValues(raw)
		if prob != nil {
			return prob
		}
		switch kind {
		case "add":
			p.Add = append(p.Add, ids...)
		case "remove":
			if len(raw) == 0 || string(raw) == "null" {
				empty := []string{}
				p.Replace = &empty
			} else {
				p.Remove = append(p.Remove, ids...)
			}
		case "replace":
			list := ids
			p.Replace = &list
		}
	}
	return nil
}

func memberValues(raw json.RawMessage) ([]string, *Problem) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, invalid("`members` must be a list of objects with a `value`.")
	}
	ids := make([]string, 0, len(list))
	for _, m := range list {
		ids = append(ids, m.Value)
	}
	return dedupe(ids), nil
}

// SameName is true when every displayName the patch asserts is the group's current name.
func (p GroupPatch) SameName(current string) bool {
	if p.BadName {
		return false
	}
	for _, n := range p.Names {
		if n != current {
			return false
		}
	}
	return true
}

// NameChanged is the 400 for an attempt to rename a group.
func GroupNameChanged() *Problem {
	return &Problem{
		Status: http.StatusBadRequest,
		Type:   "mutability",
		Detail: "`displayName` of a group (a role's name) cannot be changed.",
	}
}

// Diff is how to get from the members a group has to the ones it should have: who to add and who to
// remove. Order follows the inputs; ids are compared as given.
func Diff(have, want []string) (add, remove []string) {
	has := map[string]bool{}
	for _, h := range have {
		has[h] = true
	}
	wants := map[string]bool{}
	for _, w := range want {
		wants[w] = true
		if !has[w] {
			add = append(add, w)
		}
	}
	for _, h := range have {
		if !wants[h] {
			remove = append(remove, h)
		}
	}
	return add, remove
}

// Target is the member list a patch leads to from the current one, plus the additions and removals
// that get there. Replace wins over the incremental parts, applied in the order add then remove.
func (p GroupPatch) Target(current []string) (add, remove []string) {
	if p.Replace != nil {
		want := dedupe(append(append([]string{}, *p.Replace...), p.Add...))
		want = withoutAny(want, p.Remove)
		return Diff(current, want)
	}
	want := dedupe(append(append([]string{}, current...), p.Add...))
	want = withoutAny(want, p.Remove)
	return Diff(current, want)
}

func withoutAny(in, drop []string) []string {
	skip := map[string]bool{}
	for _, d := range drop {
		skip[d] = true
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !skip[s] {
			out = append(out, s)
		}
	}
	return out
}
