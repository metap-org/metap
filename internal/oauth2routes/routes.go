// Package oauth2routes is the optional OAuth2 authorization server endpoints (/oauth/*, /.well-known/oauth-authorization-server, /admin/oauth/clients) route group,
// mounted with web.BuildRouter(state, cors, oauth2routes.Mount, ...). It lives outside package
// httpapi so a service that doesn't serve it doesn't link its dependencies.
// HTTP surface for the oauthserver package — metap acting as an OAuth2 Authorization Server for a
// third-party client acting on behalf of a tenant's own user. Distinct from routes_auth.go's
// oauth2_login/oauth2_callback — those are the opposite direction, a tenant's user logging *into*
// metap via an external OAuth2 IdP.
// oauth_clients/oauth_authorization_codes/oauth_refresh_tokens are looked up against the shared
// platform pool (state.Pool), never Router.Begin(tenant) — /oauth/token and /oauth/revoke
// resolve which tenant a request belongs to *from the row a caller-supplied client_id/code/
// refresh-token resolves to*, which carries no tenant hint of its own.
// Deliberate simplification, not strict RFC 6749 behavior: every error from GET /oauth/authorize,
// including one raised after client_id/redirect_uri are already confirmed registered, is
// returned as a direct HTTP error response rather than a redirect carrying ?error=.... A
// conforming client still gets a clear, immediate error; it just isn't ferried back through the
// browser redirect the spec technically prescribes for that subset of failures.
// Real interactive consent: authorize renders a plain server-rendered HTML page the first time a
// (client, user) pair has no prior oauthserver.GetConsentScope covering the requested scope, and
// skips straight to the redirect once one does. Its approve/deny action
// (POST /oauth/authorize/decision) is a fetch() call from an inline <script>, not a plain HTML
// form post, specifically so it can carry the X-CSRF-Token header requireAuth's cookie-session
// CSRF defense already requires on every cookie-authenticated mutation.
// Admin client CRUD lives under /admin/oauth/clients*.
package oauth2routes

import (
	"net/http"

	"github.com/metap-org/metap/pkg/auth/jwks"

	"github.com/metap-org/metap/pkg/web"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
)

// oauthAccessTokenTTLSeconds: no config key for this yet (oauthserver's own doc comment flags it
// as a follow-up alongside client_credentials) — 1 hour matches the platform's own
// pre-config-tiers session TTL default.
const oauthAccessTokenTTLSeconds = 3600

// discoveryMetadata is RFC 8414 — endpoint paths only, not absolute URIs: this platform has no
// configured public base-URL surface today, so a strictly spec-conforming absolute-URI issuer/
// *_endpoint would need a new config key this pass doesn't add. A caller resolves these against
// whatever origin it already reached this document on, which is what every real client actually
// does in practice.
func discoveryMetadata(w http.ResponseWriter, r *http.Request, state *web.State) {
	doc := map[string]any{
		"issuer":                   jwks.JWTIssuer,
		"authorization_endpoint":   "/oauth/authorize",
		"token_endpoint":           "/oauth/token",
		"revocation_endpoint":      "/oauth/revoke",
		"response_types_supported": []string{"code"},
		"grant_types_supported": []string{
			"authorization_code",
			"refresh_token",
			"client_credentials",
		},
		"code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{
			"client_secret_basic",
			"client_secret_post",
		},
	}
	// Only the JWKS issuer can tell a resource server where to fetch verification keys.
	if state.JwksKeys != nil {
		doc["jwks_uri"] = "/.well-known/jwks.json"
	}
	httpx.WriteJSON(w, http.StatusOK, doc)
}

// client management

func Mount(r *router.Router, state *web.State) {
	acc := web.AccessGroups(r, state)
	wrap := func(h func(http.ResponseWriter, *http.Request, *web.State)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, state) }
	}
	if state.OwnClient != nil {
		acc.SelfAuth.Get("/oauth/authorize", wrap(authorize))
		acc.Public.Get("/.well-known/openid-configuration", wrap(openIDMetadata))
	} else {
		acc.Authenticated.Get("/oauth/authorize", wrap(authorizeOAuth2))
	}
	acc.Authenticated.Post("/oauth/authorize/decision", wrap(authorizeDecision))
	acc.SelfAuth.Post("/oauth/token", wrap(tokenEndpoint))
	acc.SelfAuth.Post("/oauth/revoke", wrap(revokeEndpoint))
	acc.Public.Get("/.well-known/oauth-authorization-server", wrap(discoveryMetadata))
	acc.Admin.Post("/admin/oauth/clients", wrap(createOAuthClientAdmin))
	acc.Admin.Get("/admin/oauth/clients", wrap(listOAuthClientsAdmin))
	acc.Admin.Delete("/admin/oauth/clients/{id}", wrap(revokeOAuthClientAdmin))
}
