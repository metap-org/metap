// `?fields=a,b,c` on the REST entity routes (roadmap 116): trim each record's `data` to the named
// fields. It only ever narrows what the caller was already allowed to read (permission masking
// has run before this), and the envelope (id, version, status, timestamps, ...) is always kept.
package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/permission"
)

// maxFieldsPerRequest bounds `fields`; an entity never has anywhere near this many fields.
const maxFieldsPerRequest = 200

// parseFields reads `fields` from the query. A nil set (no `fields` given) means every readable
// field. A name that is not a field of the entity is a 400 naming it; an entity this service does
// not know is left to the backend, which answers 404 itself.
func parseFields(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
	rc *permission.RequestContext,
	entity string,
	values url.Values,
) (map[string]bool, bool) {
	raw := strings.TrimSpace(values.Get("fields"))
	if raw == "" {
		return nil, true
	}
	names := strings.Split(raw, ",")
	if len(names) > maxFieldsPerRequest {
		Error(w, action.BadRequest("`fields` lists too many fields."))
		return nil, false
	}
	known, haveEntity := fieldNamesOf(r, state, rc, entity)
	set := make(map[string]bool, len(names))
	var unknown []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if haveEntity && !known[n] {
			unknown = append(unknown, "not a field of "+entity+": "+n)
			continue
		}
		set[n] = true
	}
	if len(unknown) > 0 {
		Error(
			w,
			action.BadRequest("`fields` names a field the entity does not have.").
				WithFields(map[string][]string{"fields": unknown}),
		)
		return nil, false
	}
	return set, true
}

// fieldNamesOf is the field names of the entity, false when this service does not know it.
func fieldNamesOf(
	r *http.Request,
	state *State,
	rc *permission.RequestContext,
	entity string,
) (map[string]bool, bool) {
	tenant, err := uuid.Parse(rc.TenantID)
	if err != nil {
		return nil, false
	}
	reg, err := state.MetadataFor(r.Context(), tenant)
	if err != nil || reg == nil {
		return nil, false
	}
	def, ok := reg.GetEntity(entity)
	if !ok {
		return nil, false
	}
	known := make(map[string]bool, len(def.Fields))
	for _, f := range def.Fields {
		known[f.Name] = true
	}
	return known, true
}

// projectData keeps only the named keys of a record's data (nil set: untouched).
func projectData(data action.Object, set map[string]bool) action.Object {
	if set == nil || data == nil {
		return data
	}
	out := make(action.Object, len(set))
	for k, v := range data {
		if set[k] {
			out[k] = v
		}
	}
	return out
}

// projectRecords trims every record in place; RelatedDisplay entries for dropped reference
// fields go too, so a trimmed record never carries display text for a field it no longer has.
func projectRecords(records []action.Record, set map[string]bool) {
	if set == nil {
		return
	}
	for i := range records {
		records[i].Data = projectData(records[i].Data, set)
		for k := range records[i].RelatedDisplay {
			if !set[k] {
				delete(records[i].RelatedDisplay, k)
			}
		}
	}
}
