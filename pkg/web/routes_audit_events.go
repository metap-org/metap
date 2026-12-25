// Generic /api/{entity}/{id}/audit-events — read-only create/update/delete/transition history for
// one record. Distinct from /workflow-events (state-machine transitions only) — this is
// metap-audit's general business audit trail, opt-in per entity via EntityDefinition.Audit.
// Read-only, record-level ABAC via CrudService.ListAuditEvents (which itself calls
// CheckRecordPermission internally).
package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/action"
)

func listRecordAuditEvents(records *action.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := RC(r)
		entity := r.PathValue("entity")
		recordID, err := uuid.Parse(r.PathValue("recordId"))
		if err != nil {
			Error(w, action.NotFound(""))
			return
		}

		q, ok := auditQueryFrom(w, r)
		if !ok {
			return
		}
		result, err := records.ListAuditEvents(r.Context(), entity, recordID, q, rc)
		if err != nil {
			Error(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"data": result.Data,
			"page": map[string]any{
				"nextCursor":     result.NextCursor,
				"archivedBefore": result.ArchivedBefore,
			},
		})
	}
}

// auditQueryFrom reads the page/filter query parameters:
//
//	includeChildren=true   also the history of records whose audit parent is this record
//	entities=a,b           only entries of these entities
//	actions=create,update  only these actions
//	actor=<uuid>           only this actor
//	from=, to=             RFC 3339 instants, occurredAt >= from and < to
//	cursor=, limit=        keyset paging (the previous page's page.nextCursor)
func auditQueryFrom(w http.ResponseWriter, r *http.Request) (action.AuditQuery, bool) {
	values := r.URL.Query()
	q := action.AuditQuery{IncludeChildren: values.Get("includeChildren") == "true"}
	q.Entities = commaList(values.Get("entities"))
	q.Actions = commaList(values.Get("actions"))
	if err := auditFilters(values, &q); err != "" {
		Error(w, action.BadRequest(err))
		return q, false
	}
	return q, true
}

func commaList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// auditFilters reads actor, from, to, cursor and limit into q; it returns what is wrong, or "".
func auditFilters(values url.Values, q *action.AuditQuery) string {
	if raw := values.Get("actor"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return "`actor` must be a user id."
		}
		q.ActorUserID = &id
	}
	for _, bound := range []struct {
		name string
		dst  **time.Time
	}{{"from", &q.From}, {"to", &q.To}} {
		if raw := values.Get(bound.name); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return "`" + bound.name + "` must be an RFC 3339 time."
			}
			*bound.dst = &at
		}
	}
	if raw := values.Get("cursor"); raw != "" {
		q.Cursor = &raw
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return "`limit` must be a positive integer."
		}
		q.Limit = n
	}
	return ""
}

func mountAuditEvents(r *router.Router, state *State) {
	acc := AccessGroups(r, state)
	acc.Authenticated.Get(
		"/api/{entity}/{recordId}/audit-events",
		listRecordAuditEvents(state.Crud),
	)
}
