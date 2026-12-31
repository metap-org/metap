package web

import (
	"net/http"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/web/middleware"
)

// BuildRouter builds the HTTP handler: middleware, then the core route groups every service has
// (health, metrics, metadata, auth, records, users, admin, preferences, platform/tenant config,
// workflow and audit events), then each of mounts in order — the optional groups
// (oauth2routes/cronroutes/dashboardroutes/attachmentroutes) and the service's own routes.
func BuildRouter(state *State, corsOrigins []string, mounts ...Mount) http.Handler {
	r := router.New()

	cfg := state.Config.Current()
	rateLimit := middleware.RateLimitBehind(
		time.Duration(cfg.GetU64(config.HTTPRateLimitPerMs))*time.Millisecond,
		int(cfg.GetU64(config.HTTPRateLimitBurst)),
		state.TrustedProxies,
	)
	cors := httpx.CORS(httpx.CORSOptions{
		Origins: corsOrigins,
		Methods: []string{
			http.MethodGet,
			http.MethodPost,
			http.MethodPut,
			http.MethodPatch,
			http.MethodDelete,
		},
		Headers: []string{standard.HeaderAuthorization, standard.HeaderContentType, "Accept"},
	})

	r.Use(httpx.GenerateRequestIDs)
	r.Use(httpx.Trace)
	r.Use(state.Metrics.Middleware)
	r.Use(httpx.SecurityHeaders)
	r.Use(httpx.RequestContext)
	r.Use(httpx.AtOnce(int(cfg.GetU64(config.HTTPRequestsAtOnce))))
	if state.Router != nil && state.Router.Partial() {
		r.Use(misdirected)
	}
	r.Use(requestTenant(state))
	// Recover sits just inside RequestContext on purpose: a handler panic becomes a logged 500 in
	// the standard envelope that still passes back through RequestContext (so it carries
	// x-request-id and requestId/traceId), SecurityHeaders and the metrics, instead of a dropped
	// connection. Outermost would skip all three.
	r.Use(httpx.Recover)
	r.Use(rateLimit)
	r.Use(cors)

	mountHealth(r, state)
	if state.JwksKeys != nil {
		r.Labelled(LabelPublic).Get("/.well-known/jwks.json", jwks.Handler(state.JwksKeys))
	}
	mountMetrics(r, state)
	mountMetadata(r, state)
	guard := authGuard(state)
	mountAuth(r, state, guard)
	mountSSO(r, state, guard)
	mountProviders(r, state, guard)
	mountRecords(r, state)
	mountActions(r, state)
	mountPublicConfig(r, state)
	mountWorkflowEvents(r, state)
	mountAuditEvents(r, state)
	mountAuditExport(r, state)
	mountTypedAPI(r, state)
	for _, mount := range mounts {
		if mount != nil {
			mount(r, state)
		}
	}

	return r
}
