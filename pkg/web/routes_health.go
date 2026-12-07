package web

import (
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

func mountHealth(r *router.Router) {
	r.Labelled(LabelPublic).Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
}

// WriteJSON is the shared kit helper; kept as a local name for the route handlers.
// WriteJSON writes v as the JSON body of a response with status.
var WriteJSON = httpx.WriteJSON
