package web

import (
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx/router"
)

// Router is the router a Mount registers on.
type Router = router.Router

// Mount adds a group of routes to the router BuildRouter builds. Optional route groups (OAuth2 server,
// cron jobs, dashboards, attachments) and a service's own routes are Mounts.
type Mount func(r *Router, state *State)

// A service registers every route of its own through one of these, so who may call it is said once,
// where the route is: middleware resolves the caller and refuses it before the handler runs, and the
// handler reads it with RC. A route added to the bare router has no check at all.

// Public takes no credential: health checks, metadata a browser needs before signing in.
func Public(r *Router, state *State) *Router { return AccessGroups(r, state).Public }

// Authenticated requires a valid session, token or API key.
func Authenticated(r *Router, state *State) *Router { return AccessGroups(r, state).Authenticated }

// Admin additionally requires the tenant admin role.
func Admin(r *Router, state *State) *Router { return AccessGroups(r, state).Admin }

// SelfAuth is for a handler that authenticates the request itself (a shared secret, a signed
// callback). The label records that this is on purpose.
func SelfAuth(r *Router, state *State) *Router { return AccessGroups(r, state).SelfAuth }

// HandleRecordPost registers h as the handler of POST /api/{entity}/{recordId}/{sub} (the record's id
// is available as r.PathValue("recordId")). A route module uses this instead of registering the
// pattern itself: it overlaps POST /api/{entity}/actions/{action}, and one ServeMux cannot hold both,
// so the core serves the shared shape and hands the sub-resource to its module.
func (s *State) HandleRecordPost(sub string, h http.HandlerFunc) {
	if s.recordPosts == nil {
		s.recordPosts = map[string]http.HandlerFunc{}
	}
	s.recordPosts[sub] = h
}
