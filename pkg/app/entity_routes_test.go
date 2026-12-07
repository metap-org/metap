package app

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/web"
)

// A service's literal entity routes, written with pkg/web's helpers, sit next to every generic route
// and default module: a ServeMux conflict would panic here.
func TestAServiceMayWriteAnEntitysRoutesItself(t *testing.T) {
	state := web.NewState(nil, nil, nil, nil, "", nil, nil)
	routes := func(r *web.Router, s *web.State) {
		const e = "x.things"
		authed := web.Authenticated(r, s)
		authed.Group(web.CanRead(s, e)).Get("/api/x.things", web.ListRecords(s, e))
		authed.Group(web.CanRead(s, e)).Get("/api/x.things/{id}", web.GetRecord(s, e))
		authed.Group(web.CanRead(s, e)).Post("/api/x.things/aggregate", web.AggregateRecords(s, e))
		authed.Group(web.CanCreate(s, e)).Post("/api/x.things", answer)
		authed.Group(web.CanUpdate(s, e)).Patch("/api/x.things/{id}", answer)
		authed.Group(web.CanDelete(s, e)).Delete("/api/x.things/{id}", http.HandlerFunc(answer))
		authed.Group(web.CanTransition(s, e)).
			Post("/api/x.things/{id}/transitions/{action}", answer)
		authed.Group(web.CanRunAction(s, e, "poke")).Post("/api/x.things/{id}/actions/poke", answer)
		authed.Post("/api/x.things/actions/sweep", web.RegisteredAction(s, e, "sweep", "entity"))
	}

	_, err := buildHandler(state, nil, append(DefaultModules(), routes))
	require.NoError(t, err)
	require.True(t, state.ActionRouted("x.things", "poke"))
}
