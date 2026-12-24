package web

import (
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/kit/standard"
)

func mountHealth(r *router.Router, state *State) {
	r.Labelled(LabelPublic).Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	// Whether to send requests here: /health says that the process works, and stays ok while it stops. No
	// database is asked, or one that is down would take away every copy at once, also for requests
	// that do not need it.
	r.Labelled(LabelPublic).Get("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(standard.HeaderContentType, standard.MediaTypeJSON)
		if state.Stopping.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"stopping"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	})
}
