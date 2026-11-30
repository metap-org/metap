package httpapi

import (
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

// clientIP is who is calling: the TCP peer, or behind the configured trusted proxies the address
// they report (never a header from a peer that is not trusted).
func clientIP(r *http.Request, state *AppState) string {
	return httpx.ClientIP(r, state.TrustedProxies)
}
