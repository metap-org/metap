// Generic /api/{entity}/{id}/workflow-events — read-only transition history for one record,
// parameterized by :entity the same way /attachments is. Read-only, so only Read permission is
// checked, both entity-level and record-level (ABAC), via CrudService.CheckRecordPermission.
package web

import (
	"github.com/metap-org/metap/pkg/tenancy"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/workflow"
)

func listWorkflowEvents(
	records *action.Service,
	perms *permission.PermissionService,
	tenants *tenancy.Router,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := RC(r)
		entity := r.PathValue("entity")
		recordID, err := uuid.Parse(r.PathValue("recordId"))
		if err != nil {
			Error(w, action.NotFound(""))
			return
		}

		cerr := records.CheckRecordPermission(
			r.Context(),
			entity,
			recordID,
			permission.ActionRead,
			rc,
		)
		if cerr != nil {
			Error(w, cerr)
			return
		}

		tenantID, err := perms.ScopedTenant(rc)
		if err != nil {
			Error(w, err)
			return
		}
		tx, err := tenants.Begin(r.Context(), tenantID)
		if err != nil {
			Error(w, err)
			return
		}
		events, err := workflow.ListEvents(r.Context(), tx, tenantID, entity, recordID)
		if err != nil {
			tx.Rollback(r.Context()) //nolint:errcheck
			Error(w, err)
			return
		}
		tx.Commit(r.Context()) //nolint:errcheck
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": events})
	}
}

func mountWorkflowEvents(r *router.Router, state *State) {
	acc := AccessGroups(r, state)
	acc.Authenticated.Get(
		"/api/{entity}/{recordId}/workflow-events",
		listWorkflowEvents(state.Crud, state.Permissions, state.Router),
	)
}
