package httpx

import (
	"net/http"
	"slices"

	"github.com/metap-org/metap/pkg/kit/errcode"
)

// AtOnce lets at most this many requests be under way, any number when it is not above 0. Each further one gets a 503 right
// away. Without a limit requests pile up while something behind this process hangs, until it has no memory left and all of
// them are lost. Those of the platform, /health, /ready and /metrics, always go on.
func AtOnce(most int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if most <= 0 {
			return next
		}
		places := make(chan struct{}, most)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slices.Contains([]string{"/health", "/ready", "/metrics"}, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			select {
			case places <- struct{}{}:
				defer func() { <-places }()
				next.ServeHTTP(w, r)
			default:
				w.Header().Set("Retry-After", "1")
				ServiceErrorResponse(w, http.StatusServiceUnavailable, errcode.TooBusy,
					"Too many requests are under way. Try again in a moment.", nil)
			}
		})
	}
}
