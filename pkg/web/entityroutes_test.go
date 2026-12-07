package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/metap-org/metap/pkg/kit/httpx/router"
)

// A service's literal entity routes must sit next to the generic {entity} ones without a ServeMux
// conflict (which panics at registration), and win.
func TestLiteralEntityRoutesWinOverTheGenericOnes(t *testing.T) {
	r := router.New()
	state := &State{}
	mountRecords(r, state)
	mountActions(r, state)
	mountWorkflowEvents(r, state)
	mountAuditEvents(r, state)
	for _, pattern := range []string{
		"GET /api/x.things", "POST /api/x.things", "POST /api/x.things/aggregate",
		"GET /api/x.things/{id}", "PATCH /api/x.things/{id}", "DELETE /api/x.things/{id}",
		"POST /api/x.things/{id}/transitions/{action}",
		"POST /api/x.things/{id}/actions/poke", "POST /api/x.things/actions/sweep",
	} {
		r.Handle(
			pattern,
			http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) },
			),
		)
	}

	for _, call := range [][2]string{
		{"GET", "/api/x.things"}, {"POST", "/api/x.things"}, {"POST", "/api/x.things/aggregate"},
		{"GET", "/api/x.things/1"}, {"PATCH", "/api/x.things/1"}, {"DELETE", "/api/x.things/1"},
		{"POST", "/api/x.things/1/transitions/close"},
		{"POST", "/api/x.things/1/actions/poke"}, {"POST", "/api/x.things/actions/sweep"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(call[0], call[1], nil))
		assert.Equal(t, http.StatusTeapot, w.Code, "%s %s", call[0], call[1])
	}
}
