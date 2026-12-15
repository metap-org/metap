// What a service needs to write an entity's routes itself, at literal paths ("/api/shop.orders"), and
// keep the generic routes' behaviour where it wants it. A literal path is more specific than the
// generic "/api/{entity}" pattern, so the service's route wins.
package web

import (
	"net/http"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

// ---- permission middleware ----------------------------------------------------------------------

// CanRead, CanCreate, CanUpdate and CanDelete are the generic record routes' entity-level check, for
// a route of the service's own. Group them under Authenticated.
func CanRead(state *State, entity string) router.Middleware {
	return forEntity(entity, gateEntity(state, permission.ActionRead))
}

func CanCreate(state *State, entity string) router.Middleware {
	return forEntity(entity, gateEntity(state, permission.ActionCreate))
}

func CanUpdate(state *State, entity string) router.Middleware {
	return forEntity(entity, gateEntity(state, permission.ActionUpdate))
}

func CanDelete(state *State, entity string) router.Middleware {
	return forEntity(entity, gateEntity(state, permission.ActionDelete))
}

// CanTransition is the check of POST .../{id}/transitions/{action}.
func CanTransition(state *State, entity string) router.Middleware {
	return forEntity(entity, gateTransition(state))
}

// CanRunAction is who may run a declared action (its Roles or the tenant's policies, then Requires),
// for a service that handles the action in a route of its own. Using it also tells app.Run that the
// action is served, so it needs no handler in the ActionRegistry.
func CanRunAction(state *State, entity, name string) router.Middleware {
	state.markActionRouted(entity, name)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			declared := declaredAction(state, entity, name, "")
			if declared == nil {
				Error(
					w,
					action.NewError(
						http.StatusNotFound,
						errcode.ActionNotFound,
						"No action "+name+" on entity "+entity+".",
					),
				)
				return
			}
			if !mayRunAction(w, r, state, RC(r), entity, declared) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// forEntity puts the entity a literal path names where the generic handlers and gates read it.
func forEntity(entity string, mw router.Middleware) router.Middleware {
	return func(next http.Handler) http.Handler {
		inner := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("entity", entity)
			inner.ServeHTTP(w, r)
		})
	}
}

func (s *State) markActionRouted(entity, name string) {
	if s.routedActions == nil {
		s.routedActions = map[string]bool{}
	}
	s.routedActions[entity+" "+name] = true
}

// ActionRouted reports whether a service's own route handles the action (CanRunAction).
func (s *State) ActionRouted(entity, name string) bool { return s.routedActions[entity+" "+name] }

// ---- generic handlers of one entity -------------------------------------------------------------

// RecordRoutes serves entity's records with the generic handlers: list, read, aggregate, create,
// update, delete and transition, each behind its permission. It is for an entity that needs nothing
// beyond the record service's own rules; one that does writes those routes itself and keeps
// ListRecords and the others for the rest. authed is a router from Authenticated.
func RecordRoutes(authed *Router, state *State, entity string) {
	base := "/api/" + entity
	read := authed.Group(CanRead(state, entity))
	read.Get(base, ListRecords(state, entity))
	read.Get(base+"/{id}", GetRecord(state, entity))
	read.Post(base+"/aggregate", AggregateRecords(state, entity))
	authed.Group(CanCreate(state, entity)).
		Post(base, entityHandler(state, entity, recordRoutes.createRecord))
	authed.Group(CanUpdate(state, entity)).
		Patch(base+"/{id}", entityHandler(state, entity, recordRoutes.updateRecord))
	authed.Group(CanDelete(state, entity)).
		Delete(base+"/{id}", entityHandler(state, entity, recordRoutes.deleteRecord))
	authed.Group(CanTransition(state, entity)).
		Post(base+"/{id}/transitions/{action}", entityHandler(state, entity, recordRoutes.transitionRecord))
}

// ListRecords, GetRecord and AggregateRecords are the generic read handlers of entity: filters, sort,
// paging, field permissions and the response shape stay metap's.
func ListRecords(state *State, entity string) http.HandlerFunc {
	return entityHandler(state, entity, recordRoutes.listRecords)
}

func GetRecord(state *State, entity string) http.HandlerFunc {
	return entityHandler(state, entity, recordRoutes.getRecord)
}

func AggregateRecords(state *State, entity string) http.HandlerFunc {
	return entityHandler(state, entity, recordRoutes.aggregateRecords)
}

func entityHandler(
	state *State,
	entity string,
	h func(recordRoutes, http.ResponseWriter, *http.Request),
) http.HandlerFunc {
	routes := newRecordRoutes(state)
	return func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("entity", entity)
		h(routes, w, r)
	}
}

// ---- declared actions ---------------------------------------------------------------------------

// RegisteredAction serves an action registered in the ActionRegistry at a literal path, exactly as the
// generic action route does (gate included). scope is metadata.ActionScopeRecord or Entity.
func RegisteredAction(state *State, entity, name, scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("entity", entity)
		r.SetPathValue("action", name)
		invokeDeclaredAction(w, r, state, scope)
	}
}

// DecodeActionInput reads an action's body, {"input": {...}}, and the input strictly into dst (nil:
// the action takes none, and what is sent is ignored). It answers a bad body itself.
func DecodeActionInput(w http.ResponseWriter, r *http.Request, dst any) bool {
	var body actionBody
	if r.ContentLength != 0 && !decodeActionBody(w, r, &body) {
		return false
	}
	if dst == nil {
		return true
	}
	if err := action.DecodeInput(body.Input, dst); err != nil {
		Error(w, err)
		return false
	}
	return true
}

// declaredAction is entity's declaration of name; scope "" matches either.
func declaredAction(state *State, entity, name, scope string) *metadata.EntityAction {
	reg := state.Metadata.Load()
	if reg == nil {
		return nil
	}
	def, ok := reg.GetEntity(entity)
	if !ok {
		return nil
	}
	for i, a := range def.Actions {
		if a.Name == name && (scope == "" || a.Scope == scope) {
			return &def.Actions[i]
		}
	}
	return nil
}

// mayRunAction decides who may run a declared action, answering a refusal itself.
func mayRunAction(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
	rc *permission.RequestContext,
	entity string,
	declared *metadata.EntityAction,
) bool {
	d, err := state.Permissions.CanRunAction(r.Context(), rc, entity, declared.Name, declared.Roles)
	if err != nil {
		Error(w, err)
		return false
	}
	if !d.Allowed {
		Error(w, action.Forbidden("You may not run this action."))
		return false
	}
	return actionRequirementMet(w, r, state, rc, entity, declared.Requires)
}
