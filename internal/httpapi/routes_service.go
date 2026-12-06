// The pieces a service needs to write an entity's routes itself, at literal paths
// ("/api/shop.orders"), and keep the generic routes' behaviour where it wants it. A literal path is
// more specific than the generic "/api/{entity}" pattern, so the service's route wins.
package httpapi

import (
	"net/http"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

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

// GateEntity is the generic record routes' entity-level check for verb, on entity.
func GateEntity(state *AppState, entity string, verb permission.EntityAction) router.Middleware {
	return forEntity(entity, gateEntity(state, verb))
}

// GateTransition is the check of POST .../{id}/transitions/{action} on entity.
func GateTransition(state *AppState, entity string) router.Middleware {
	return forEntity(entity, gateTransition(state))
}

// GateAction is who may run a declared action (its Roles or the tenant's policies, then Requires),
// for a service that handles the action in a route of its own. Using it also tells app.Run that the
// action is served, so it needs no handler in the ActionRegistry.
func GateAction(state *AppState, entity, name string) router.Middleware {
	state.markActionRouted(entity, name)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			declared := declaredAction(state, entity, name, "")
			if declared == nil {
				writeServiceError(w, http.StatusNotFound, errcode.ActionNotFound, "No action "+name+" on entity "+entity+".", nil)
				return
			}
			if !mayRunAction(w, r, state, RC(r), entity, declared) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *AppState) markActionRouted(entity, name string) {
	if s.routedActions == nil {
		s.routedActions = map[string]bool{}
	}
	s.routedActions[entity+" "+name] = true
}

// ActionRouted reports whether a service's own route handles the action (GateAction).
func (s *AppState) ActionRouted(entity, name string) bool { return s.routedActions[entity+" "+name] }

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
		writeCrudError(w, err)
		return false
	}
	return true
}

// RecordList, RecordGet and RecordAggregate are the generic read handlers of entity.
func RecordList(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, listRecords)
}

func RecordGet(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, getRecord)
}

func RecordAggregate(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, aggregateRecords)
}

func entityHandler(state *AppState, entity string, h func(http.ResponseWriter, *http.Request, *AppState)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("entity", entity)
		h(w, r, state)
	}
}

// RegisteredAction serves an action registered in the ActionRegistry at a literal path, exactly as
// the generic action route does (gate included). scope is metadata.ActionScopeRecord or Entity.
func RegisteredAction(state *AppState, entity, name, scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("entity", entity)
		r.SetPathValue("action", name)
		invokeDeclaredAction(w, r, state, scope)
	}
}

// declaredAction is entity's declaration of name; scope "" matches either.
func declaredAction(state *AppState, entity, name, scope string) *metadata.EntityAction {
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
func mayRunAction(w http.ResponseWriter, r *http.Request, state *AppState, rc *permission.RequestContext, entity string, declared *metadata.EntityAction) bool {
	d, err := state.Permissions.CanRunAction(r.Context(), rc, entity, declared.Name, declared.Roles)
	if err != nil {
		writeInternalError(w, err)
		return false
	}
	if !d.Allowed {
		writeServiceError(w, http.StatusForbidden, errcode.Forbidden, "You may not run this action.", nil)
		return false
	}
	return actionRequirementMet(w, r, state, rc, entity, declared.Requires)
}

// RecordCreate, RecordUpdate, RecordDelete and RecordTransition are the generic write handlers of
// entity: the record service's own, for an entity whose writes need nothing of the service's own.
func RecordCreate(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, createRecord)
}

func RecordUpdate(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, updateRecord)
}

func RecordDelete(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, deleteRecord)
}

func RecordTransition(state *AppState, entity string) http.HandlerFunc {
	return entityHandler(state, entity, transitionRecord)
}
