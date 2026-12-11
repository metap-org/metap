package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/permission"
)

// maxExpandFields bounds GET /api/{entity}?expand=: each named field costs one batched read per
// maxIDsPerRequest ids.
const maxExpandFields = 5

// expandField is one reference field to resolve: its name and the entity it points at.
type expandField struct {
	name   string
	target string
}

// parseExpand reads ?expand=a,b. Each name must be a field of the entity that points at a record
// (a reference field, or a field marked RefersTo) of an entity this service serves; anything else
// is a 400 naming it. nil: no expand asked.
func parseExpand(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
	rc *permission.RequestContext,
	entity string,
	values url.Values,
) ([]expandField, bool) {
	raw := strings.TrimSpace(values.Get("expand"))
	if raw == "" {
		return nil, true
	}
	names := strings.Split(raw, ",")
	if len(names) > maxExpandFields {
		Error(w, action.BadRequest("`expand` names too many fields."))
		return nil, false
	}
	tenant, err := uuid.Parse(rc.TenantID)
	if err != nil {
		Error(w, action.BadRequest("`expand` needs a tenant."))
		return nil, false
	}
	reg, err := state.MetadataFor(r.Context(), tenant)
	if err != nil {
		Error(w, err)
		return nil, false
	}
	if reg == nil {
		Error(w, action.NotFound(""))
		return nil, false
	}
	def, ok := reg.GetEntity(entity)
	if !ok {
		Error(w, action.NotFound(""))
		return nil, false
	}
	targets := make(map[string]string, len(def.Fields))
	for _, f := range def.Fields {
		if f.RefEntity != nil {
			targets[f.Name] = *f.RefEntity
		}
	}
	var out []expandField
	var bad []string
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		target, isRef := targets[n]
		switch {
		case !isRef:
			bad = append(bad, "not a reference field of "+entity+": "+n)
		case !servedHere(reg.GetEntity, target):
			bad = append(bad, "points at an entity this service does not serve: "+n)
		default:
			out = append(out, expandField{
				name:   n,
				target: target,
			})
		}
	}
	if len(bad) > 0 {
		Error(
			w,
			action.BadRequest("`expand` names a field that cannot be expanded.").
				WithFields(map[string][]string{"expand": bad}),
		)
		return nil, false
	}
	return out, true
}

func servedHere[D any](get func(string) (D, bool), entity string) bool {
	_, ok := get(entity)
	return ok
}

// expandRecords sets records[i].Expanded for every asked field: the referenced record, read with
// the caller's own rights in one batch per field, or nil when the record is gone or the caller may
// not read it (never an error for that). A field the caller cannot read carries no id, so it
// expands to nil too.
func expandRecords(
	ctx context.Context,
	backend action.Backend,
	rc *permission.RequestContext,
	records []action.Record,
	fields []expandField,
) error {
	if len(fields) == 0 || len(records) == 0 {
		return nil
	}
	for i := range records {
		records[i].Expanded = make(map[string]*action.Record, len(fields))
	}
	for _, f := range fields {
		ids := map[uuid.UUID]bool{}
		for _, rec := range records {
			if id, ok := referencedID(rec.Data[f.name]); ok {
				ids[id] = true
			}
		}
		found, err := readMany(ctx, backend, rc, f.target, ids)
		if err != nil {
			return err
		}
		for i := range records {
			records[i].Expanded[f.name] = nil
			if id, ok := referencedID(records[i].Data[f.name]); ok {
				records[i].Expanded[f.name] = found[id]
			}
		}
	}
	return nil
}

// readMany reads ids of entity in batches of maxIDsPerRequest; ids the caller may not read, or an
// entity they may not read at all, are simply absent.
func readMany(
	ctx context.Context,
	backend action.Backend,
	rc *permission.RequestContext,
	entity string,
	ids map[uuid.UUID]bool,
) (map[uuid.UUID]*action.Record, error) {
	found := make(map[uuid.UUID]*action.Record, len(ids))
	batch := make([]uuid.UUID, 0, maxIDsPerRequest)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		results, err := backend.GetMany(ctx, entity, batch, rc)
		if e, ok := action.AsError(err); ok && e.Status == http.StatusForbidden {
			// The caller may not read the entity at all: every reference stays unresolved.
			batch = batch[:0]
			return nil
		}
		if err != nil {
			return err
		}
		for _, res := range results {
			rec := res.Record
			found[rec.ID] = &rec
		}
		batch = batch[:0]
		return nil
	}
	for id := range ids {
		batch = append(batch, id)
		if len(batch) == maxIDsPerRequest {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return found, nil
}

// referencedID reads the id a reference field holds: the raw JSON the record service returns, a
// string, or a uuid value.
func referencedID(v any) (uuid.UUID, bool) {
	switch x := v.(type) {
	case json.RawMessage:
		var s string
		if json.Unmarshal(x, &s) != nil {
			return uuid.Nil, false
		}
		id, err := uuid.Parse(s)
		return id, err == nil
	case uuid.UUID:
		return x, x != uuid.Nil
	case [16]byte:
		id := uuid.UUID(x)
		return id, id != uuid.Nil
	case string:
		id, err := uuid.Parse(x)
		return id, err == nil
	case fmt.Stringer:
		id, err := uuid.Parse(x.String())
		return id, err == nil
	}
	return uuid.Nil, false
}
