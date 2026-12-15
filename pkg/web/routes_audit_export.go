// GET /admin/audit/export — the tenant's audit trail as a file (roadmap 115 M9). Admin only, the
// tenant is the caller's. Same filters as the search (GET /admin/audit), but the whole matching
// history streams out page by page instead of one page: format=csv (default) or json (one JSON
// array). It is a hand-written route, not a typed operation, because what it answers is a file.
package web

import (
	"encoding/csv"
	"encoding/json"
	"github.com/metap-org/metap/pkg/permission"
	"net/http"
	"strconv"
	"time"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/internal/admin/trail"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// auditExportCSVHeader is the CSV column order.
var auditExportCSVHeader = []string{
	"seq",
	"occurredAt",
	"entity",
	"recordId",
	"action",
	"transitionAction",
	"actorUserId",
	"reason",
	"diff",
	"hash",
}

func exportAudit(store audit.Store, perms *permission.PermissionService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := RC(r)
		if store == nil {
			Error(
				w,
				action.NewError(
					http.StatusServiceUnavailable,
					"audit_unavailable",
					"The audit trail is not configured.",
				),
			)
			return
		}
		tenant, err := perms.ScopedTenant(rc)
		if err != nil {
			Error(w, action.NewError(http.StatusUnauthorized, errcode.Unauthorized, ""))
			return
		}
		values := r.URL.Query()
		req := &trail.SearchAuditRequest{
			ActorUserId: values.Get("actor"),
			Entity:      values.Get("entity"),
			RecordId:    values.Get("record"),
			From:        values.Get("from"),
			To:          values.Get("to"),
		}
		req.Actions = commaList(values.Get("actions"))
		q, bad := trail.SearchFromRequest(req)
		if bad != "" {
			Error(w, action.BadRequest(bad))
			return
		}
		format := values.Get("format")
		if format == "" {
			format = "csv"
		}
		if format != "csv" && format != "json" {
			Error(w, action.BadRequest("`format` must be csv or json."))
			return
		}

		name := "audit-" + time.Now().UTC().Format("20060102T150405Z") + "." + format
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		export := jsonExport
		if format == "csv" {
			export = csvExport
		}
		emit, finish := export(w)

		q.Limit = audit.MaxPageSize
		search := func(q audit.SearchQuery) ([]audit.Row, error) {
			return store.Search(r.Context(), tenant, q)
		}
		if everyPage(search, q, emit) {
			finish()
		}
	}
}

func mountAuditExport(r *router.Router, state *State) {
	acc := AccessGroups(r, state)
	acc.Admin.Get(
		"/admin/audit/export",
		exportAudit(state.Audit, state.Permissions),
	)
}

// csvExport and jsonExport start the body and return how to write a row and how to end it.
func csvExport(w http.ResponseWriter) (func(audit.Row), func()) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	cw := csv.NewWriter(w)
	_ = cw.Write(auditExportCSVHeader)
	emit := func(row audit.Row) {
		e := trail.View(row)
		seq := ""
		if row.Seq != nil {
			seq = strconv.FormatInt(*row.Seq, 10)
		}
		_ = cw.Write([]string{seq, e.OccurredAt, e.Entity, e.RecordId, e.Action,
			e.TransitionAction, e.ActorUserId, e.Reason, e.DiffJson, e.Hash})
	}
	return emit, cw.Flush
}

func jsonExport(w http.ResponseWriter) (func(audit.Row), func()) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("["))
	separator := ""
	emit := func(row audit.Row) {
		b, err := json.Marshal(row)
		if err != nil {
			return
		}
		_, _ = w.Write([]byte(separator))
		separator = ","
		_, _ = w.Write(b)
	}
	finish := func() {
		_, _ = w.Write([]byte("]"))
	}
	return emit, finish
}

// everyPage emits every row the search matches. False means a read failed: the headers are gone by
// then, and the truncated file is the signal.
func everyPage(
	search func(audit.SearchQuery) ([]audit.Row, error),
	q audit.SearchQuery,
	emit func(audit.Row),
) bool {
	for {
		rows, err := search(q)
		if err != nil {
			return false
		}
		page := rows[:min(len(rows), q.Limit)]
		for _, row := range page {
			emit(row)
		}
		if len(rows) <= q.Limit {
			return true
		}
		last := page[len(page)-1]
		q.After = &audit.Cursor{
			OccurredAt: last.OccurredAt,
			ID:         last.ID,
		}
	}
}
