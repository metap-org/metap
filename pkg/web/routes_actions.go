// Declared actions over REST (roadmap 116): POST /api/{entity}/{id}/actions/{action} for an action
// on one record, POST /api/{entity}/actions/{action} for one on the entity. Only actions the
// entity declares (EntityDefinition.Actions) and the service registers run; the handler reads and
// writes with the caller's own RequestContext, so permissions bound it as they bound plain CRUD.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

type actionBody struct {
	Input action.Object `json:"input"`
}

func invokeDeclaredAction(w http.ResponseWriter, r *http.Request, state *State, scope string) {
	rc := RC(r)
	entity, verb := r.PathValue("entity"), r.PathValue("action")
	notFound := func() {
		Error(
			w,
			action.NewError(
				http.StatusNotFound,
				errcode.ActionNotFound,
				"No action "+verb+" on entity "+entity+".",
			),
		)
	}
	if state.Actions == nil {
		notFound()
		return
	}
	declared := declaredAction(state, entity, verb, scope)
	if declared == nil {
		notFound()
		return
	}
	// Who may run it is decided before anything about the request is read: the tenant's policies on
	// the action, else the roles the action declares.
	if !mayRunAction(w, r, state, rc, entity, declared) {
		return
	}
	call := action.Call{
		Entity: entity,
		Name:   verb,
		Input:  action.Object{},
		RC:     rc,
	}
	if scope == metadata.ActionScopeRecord {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			Error(w, action.NotFound(""))
			return
		}
		call.ID = id
	}
	if r.ContentLength != 0 {
		var body actionBody
		if !decodeActionBody(w, r, &body) {
			return
		}
		if body.Input != nil {
			call.Input = body.Input
		}
	}
	result, err := state.Actions.Invoke(r.Context(), call)
	if err != nil {
		Error(w, err)
		return
	}
	if result == nil {
		result = action.Object{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": result})
}

// decodeActionBody is DecodeJSONBody for the {"input": {...}} envelope, which takes no other key.
// Dropping one would run the action without the input the caller sent, flat or under a misspelt key,
// and an action whose fields are all optional would go ahead on its defaults.
func decodeActionBody(w http.ResponseWriter, r *http.Request, dst *actionBody) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, httpx.DefaultMaxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return true
	case errors.As(err, &tooLarge):
		Error(
			w,
			action.NewError(
				http.StatusRequestEntityTooLarge,
				errcode.PayloadTooLarge,
				"Request body is too large.",
			),
		)
	default:
		Error(
			w,
			action.BadRequest(
				`Invalid request body: an action takes {"input": {...}} and no other key.`,
			),
		)
	}
	return false
}

func mountActions(r *router.Router, state *State) {
	acc := AccessGroups(r, state)
	// POST /api/{entity}/{first}/{second} is two things a ServeMux cannot hold as two patterns
	// (they overlap whenever {first} could be the word "actions"): an action on the entity
	// (first == "actions") and a sub-resource of a record that a route module registered with
	// State.HandleRecordPost (first is the record id, second the sub-resource: "attachments").
	acc.Authenticated.Post(
		"/api/{entity}/{first}/{second}",
		func(w http.ResponseWriter, req *http.Request) {
			first, second := req.PathValue("first"), req.PathValue("second")
			if first == "actions" {
				req.SetPathValue("action", second)
				invokeDeclaredAction(w, req, state, metadata.ActionScopeEntity)
				return
			}
			if h := state.recordPosts[second]; h != nil {
				req.SetPathValue("recordId", first)
				h(w, req)
				return
			}
			Error(w, action.NewError(http.StatusNotFound, errcode.NotFound, "No such route."))
		},
	)
	acc.Authenticated.Post(
		"/api/{entity}/{id}/actions/{action}",
		func(w http.ResponseWriter, r *http.Request) {
			invokeDeclaredAction(w, r, state, metadata.ActionScopeRecord)
		},
	)
}

// actionRequirementMet enforces EntityAction.Requires: the entity-level permission the action's
// declaration names, checked before the handler (and so before anything it does outside records).
func actionRequirementMet(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
	rc *permission.RequestContext,
	entity, requires string,
) bool {
	if requires == "" {
		return true
	}
	var d permission.PermissionDecision
	var err error
	switch requires {
	case permission.PolicyActionRead:
		d, err = state.Permissions.CanReadEntity(r.Context(), rc, entity)
	case permission.PolicyActionCreate:
		d, err = state.Permissions.CanCreateEntity(r.Context(), rc, entity)
	case permission.PolicyActionUpdate:
		d, err = state.Permissions.CanUpdateEntity(r.Context(), rc, entity)
	case permission.PolicyActionDelete:
		d, err = state.Permissions.CanDeleteEntity(r.Context(), rc, entity)
	case permission.PolicyActionTransition:
		d, err = state.Permissions.CanTransitionEntity(r.Context(), rc, entity)
	default:
		err = fmt.Errorf("action requires unknown permission %q", requires)
	}
	if err != nil {
		Error(w, err)
		return false
	}
	if !d.Allowed {
		Error(w, action.Forbidden("You may not run this action."))
		return false
	}
	return true
}
