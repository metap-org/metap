// REST entity CRUD — /api/{entity}*.
// A write to the AUTH_CONTEXT_ENTITY invalidates the auth-context cache inside crud.CrudService
// (WithContextInvalidation, chained on by app.Run), so these handlers do not.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

// reservedQueryKeys are list parameters, never field filters. "ids", "expand" and "fields" are
// roadmap 116's, all served here (expand within this service, roadmap 129).
var reservedQueryKeys = map[string]bool{
	"limit":     true,
	"sort":      true,
	"cursor":    true,
	"listView":  true,
	"jql":       true,
	"offset":    true,
	"search":    true,
	"withTotal": true,
	"ids":       true,
	"expand":    true,
	"fields":    true,
}

// maxIDsPerRequest bounds GET /api/{entity}?ids=.
const maxIDsPerRequest = 200

func parseListInput(w http.ResponseWriter, values map[string][]string) (query.ListInput, bool) {
	limit := int64(30)
	if raw := firstValue(values, "limit"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 || n > 200 {
			Error(w, action.BadRequest("`limit` must be a positive integer no greater than 200."))
			return query.ListInput{}, false
		}
		limit = n
	}

	var filters [][2]string
	for k, vs := range values {
		if reservedQueryKeys[k] || len(vs) == 0 {
			continue
		}
		filters = append(filters, [2]string{k, vs[0]})
	}

	input := query.ListInput{
		Limit:   limit,
		Filters: filters,
	}
	for _, optional := range []struct {
		key string
		dst **string
	}{
		{"sort", &input.Sort},
		{"cursor", &input.Cursor},
		{"listView", &input.ListView},
		{"jql", &input.JQL},
		{"search", &input.Search},
	} {
		if v := firstValue(values, optional.key); v != "" {
			*optional.dst = &v
		}
	}
	if raw := firstValue(values, "offset"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			Error(
				w,
				action.NewError(
					http.StatusBadRequest,
					errcode.InvalidOffset,
					"`offset` must be a non-negative integer.",
				),
			)
			return query.ListInput{}, false
		}
		input.Offset = n
	}
	input.WithTotal = firstValue(values, "withTotal") == "true"
	return input, true
}

// listRecordsByID is GET /api/{entity}?ids=a,b,c: the records with those ids that exist and the
// caller may read, in one call (what an `expand` across services batches into). Unknown, deleted
// or denied ids are simply absent.
func (h recordRoutes) listRecordsByID(
	w http.ResponseWriter,
	r *http.Request,
	rc *permission.RequestContext,
	entity, raw string,
) {
	fields, ok := h.parseFields(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	expand, ok := h.parseExpand(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxIDsPerRequest {
		Error(
			w,
			action.BadRequest("`ids` may list at most "+strconv.Itoa(maxIDsPerRequest)+" ids."),
		)
		return
	}
	ids := make([]uuid.UUID, 0, len(parts))
	for _, p := range parts {
		id, err := uuid.Parse(strings.TrimSpace(p))
		if err != nil {
			Error(
				w,
				action.BadRequest("`ids` must be comma-separated record ids.").
					WithFields(map[string][]string{"ids": {"not a record id: " + p}}),
			)
			return
		}
		ids = append(ids, id)
	}
	results, err := h.records().GetMany(r.Context(), entity, ids, rc)
	if err != nil {
		Error(w, err)
		return
	}
	records := make([]action.Record, 0, len(results))
	for _, res := range results {
		records = append(records, res.Record)
	}
	if err := expandRecords(r.Context(), h.records(), rc, records, expand); err != nil {
		Error(w, err)
		return
	}
	projectRecords(records, fields)
	httpx.WriteJSON(
		w,
		http.StatusOK,
		map[string]any{"data": records, "page": map[string]any{"limit": len(ids)}},
	)
}

func firstValue(values map[string][]string, key string) string {
	if vs, ok := values[key]; ok && len(vs) > 0 {
		return vs[0]
	}
	return ""
}

func (h recordRoutes) listRecords(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	if raw := r.URL.Query().Get("ids"); raw != "" {
		h.listRecordsByID(w, r, rc, entity, raw)
		return
	}
	fields, ok := h.parseFields(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	expand, ok := h.parseExpand(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	input, ok := parseListInput(w, r.URL.Query())
	if !ok {
		return
	}

	result, err := h.records().List(r.Context(), entity, input, rc)
	if err != nil {
		Error(w, err)
		return
	}
	backend := h.records()
	if err := expandRecords(r.Context(), backend, rc, result.Data, expand); err != nil {
		Error(w, err)
		return
	}
	projectRecords(result.Data, fields)
	page := map[string]any{
		"limit":      result.Page.Limit,
		"nextCursor": result.Page.NextCursor,
		"offset":     result.Page.Offset,
	}
	if result.Page.Total != nil {
		page["total"] = *result.Page.Total
	}
	httpx.WriteJSON(
		w,
		http.StatusOK,
		map[string]any{"data": result.Data, "page": page, "capabilities": result.Capabilities},
	)
}

func (h recordRoutes) getRecord(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, action.NotFound(""))
		return
	}

	fields, ok := h.parseFields(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	expand, ok := h.parseExpand(w, r, rc, entity, r.URL.Query())
	if !ok {
		return
	}
	result, err := h.records().Get(r.Context(), entity, id, rc)
	if err != nil {
		Error(w, err)
		return
	}
	one := []action.Record{result.Record}
	if err := expandRecords(r.Context(), h.records(), rc, one, expand); err != nil {
		Error(w, err)
		return
	}
	result.Record = one[0]
	result.Record.Data = projectData(result.Record.Data, fields) // get carries no RelatedDisplay
	// The record plus a "capabilities" key merged in at the top level.
	recordJSON, err := json.Marshal(result.Record)
	if err != nil {
		Error(w, err)
		return
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(recordJSON, &data); err != nil {
		Error(w, err)
		return
	}
	capsJSON, _ := json.Marshal(result.Capabilities)
	data["capabilities"] = capsJSON
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

type recordBody struct {
	Data   action.Object `json:"data"`
	Reason *string       `json:"reason,omitempty"`
}

func (h recordRoutes) createRecord(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	var body recordBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}

	result, err := h.records().Create(r.Context(), entity, body.Data, rc, body.Reason)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"data": result})
}

type updateBody struct {
	Version int32         `json:"version"`
	Data    action.Object `json:"data"`
	Reason  *string       `json:"reason,omitempty"`
}

func (h recordRoutes) updateRecord(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, action.NotFound(""))
		return
	}
	var body updateBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}

	result, err := h.records().
		Update(r.Context(), entity, id, body.Version, body.Data, rc, body.Reason)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": result})
}

type deleteBody struct {
	Version int32   `json:"version"`
	Reason  *string `json:"reason,omitempty"`
}

func (h recordRoutes) deleteRecord(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, action.NotFound(""))
		return
	}
	var body deleteBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}

	result, err := h.records().
		Delete(r.Context(), entity, id, body.Version, rc, body.Reason)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": result})
}

type transitionBody struct {
	Version int32         `json:"version"`
	Data    action.Object `json:"data,omitempty"`
	Reason  *string       `json:"reason,omitempty"`
}

func (h recordRoutes) transitionRecord(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, action.NotFound(""))
		return
	}
	verb := r.PathValue("action")
	var body transitionBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}

	result, err := h.records().
		Transition(r.Context(), entity, id, action.Move{
			Action:          verb,
			ExpectedVersion: body.Version,
		}, body.Data, rc, body.Reason)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": result})
}

// aggregateRecords: POST /api/{entity}/aggregate's body is query.AggregateSpec directly — the
// same raw wire shape every other transport would parse too. A POST rather than query params
// because the metric/filter set is a structured object, not a flat string map.
func (h recordRoutes) aggregateRecords(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	entity := r.PathValue("entity")
	var spec query.AggregateSpec
	if err := httpx.DecodeJSON(w, r, &spec, 0); err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			Error(
				w,
				action.NewError(
					http.StatusRequestEntityTooLarge,
					errcode.PayloadTooLarge,
					"Request body is too large.",
				),
			)
			return
		}
		Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.InvalidAggregate,
				"Invalid request body.",
			),
		)
		return
	}

	result, err := h.records().Aggregate(r.Context(), entity, spec, rc)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": result})
}

// recordRoutes are the REST record routes, /api/{entity}. records is read per request (the backend
// the service chose, wrapper included); metadata is the tenant's entity registry.
type recordRoutes struct {
	records  func() action.Backend
	metadata func(ctx context.Context, tenant uuid.UUID) (*metadata.MetadataRegistry, error)
}

func newRecordRoutes(state *State) recordRoutes {
	return recordRoutes{
		records:  state.RecordBackend,
		metadata: state.MetadataFor,
	}
}

func mountRecords(r *router.Router, state *State) {
	acc := AccessGroups(r, state)
	h := newRecordRoutes(state)
	// Each route is gated on the entity-level policy for its verb before its handler runs.
	read, create := gateEntity(
		state,
		permission.ActionRead,
	), gateEntity(
		state,
		permission.ActionCreate,
	)
	update, del := gateEntity(
		state,
		permission.ActionUpdate,
	), gateEntity(
		state,
		permission.ActionDelete,
	)
	acc.Authenticated.Handle("GET /api/{entity}", read(http.HandlerFunc(h.listRecords)))
	acc.Authenticated.Handle("POST /api/{entity}", create(http.HandlerFunc(h.createRecord)))
	acc.Authenticated.Handle(
		"POST /api/{entity}/aggregate",
		read(http.HandlerFunc(h.aggregateRecords)),
	)
	acc.Authenticated.Handle("GET /api/{entity}/{id}", read(http.HandlerFunc(h.getRecord)))
	acc.Authenticated.Handle("PATCH /api/{entity}/{id}", update(http.HandlerFunc(h.updateRecord)))
	acc.Authenticated.Handle("DELETE /api/{entity}/{id}", del(http.HandlerFunc(h.deleteRecord)))
	acc.Authenticated.Handle(
		"POST /api/{entity}/{id}/transitions/{action}",
		gateTransition(state)(http.HandlerFunc(h.transitionRecord)),
	)
}
