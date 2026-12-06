package web

import (
	"net/http"

	"github.com/metap-org/metap/internal/httpapi"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/permission"
)

// A service that wants an entity's endpoints readable in its own code writes them at literal paths,
// inside an access group, each under the check it needs:
//
//	authed := web.Authenticated(r, state)
//	authed.Group(web.CanRead(state, "shop.orders")).Get("/api/shop.orders", web.ListRecords(state, "shop.orders"))
//	authed.Group(web.CanCreate(state, "shop.orders")).Post("/api/shop.orders", orders.Create)
//
// A literal path wins over the generic "/api/{entity}" one. The checks are the generic routes' own;
// what the record service decides per record (conditions, scopes, field rules) it still decides.

// CanRead, CanCreate, CanUpdate and CanDelete are the entity-level permission checks.
func CanRead(state *State, entity string) router.Middleware {
	return httpapi.GateEntity(state, entity, permission.ActionRead)
}

func CanCreate(state *State, entity string) router.Middleware {
	return httpapi.GateEntity(state, entity, permission.ActionCreate)
}

func CanUpdate(state *State, entity string) router.Middleware {
	return httpapi.GateEntity(state, entity, permission.ActionUpdate)
}

func CanDelete(state *State, entity string) router.Middleware {
	return httpapi.GateEntity(state, entity, permission.ActionDelete)
}

// CanTransition is the check for the workflow action the path's {action} names.
func CanTransition(state *State, entity string) router.Middleware {
	return httpapi.GateTransition(state, entity)
}

// CanRunAction is who may run a declared action, for a route of the service's own that handles it
// (app.Run then asks no registered handler for it).
func CanRunAction(state *State, entity, name string) router.Middleware {
	return httpapi.GateAction(state, entity, name)
}

// ListRecords, GetRecord and AggregateRecords are the generic read handlers of one entity.
func ListRecords(state *State, entity string) http.HandlerFunc {
	return httpapi.RecordList(state, entity)
}

func GetRecord(state *State, entity string) http.HandlerFunc {
	return httpapi.RecordGet(state, entity)
}

func AggregateRecords(state *State, entity string) http.HandlerFunc {
	return httpapi.RecordAggregate(state, entity)
}

// RegisteredAction serves an action of the ActionRegistry at a literal path, as the generic action
// route does, check included. scope is metadata.ActionScopeRecord or metadata.ActionScopeEntity.
func RegisteredAction(state *State, entity, name, scope string) http.HandlerFunc {
	return httpapi.RegisteredAction(state, entity, name, scope)
}

// DecodeActionInput reads {"input": {...}}, the input strictly into dst (nil: none is taken). It
// answers a bad body itself.
func DecodeActionInput(w http.ResponseWriter, r *http.Request, dst any) bool {
	return httpapi.DecodeActionInput(w, r, dst)
}

// RecordRoutes mounts the standard endpoints of an entity at literal paths, each under its own
// check, all served by the record service: list, get, aggregate, create, update, delete and the
// workflow move. For an entity whose writes need nothing of the service's own; one that does writes
// these routes itself (see the examples above) and points the write routes at its own handlers.
// authed is the signed-in group (Authenticated).
func RecordRoutes(authed *router.Router, state *State, entity string) {
	base := "/api/" + entity
	read := authed.Group(CanRead(state, entity))
	read.Get(base, ListRecords(state, entity))
	read.Get(base+"/{id}", GetRecord(state, entity))
	read.Post(base+"/aggregate", AggregateRecords(state, entity))
	authed.Group(CanCreate(state, entity)).Post(base, httpapi.RecordCreate(state, entity))
	authed.Group(CanUpdate(state, entity)).Patch(base+"/{id}", httpapi.RecordUpdate(state, entity))
	authed.Group(CanDelete(state, entity)).Delete(base+"/{id}", httpapi.RecordDelete(state, entity))
	authed.Group(CanTransition(state, entity)).Post(base+"/{id}/transitions/{action}", httpapi.RecordTransition(state, entity))
}
