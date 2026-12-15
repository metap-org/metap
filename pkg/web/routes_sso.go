// Single sign-on over OIDC and SAML (roadmap 115 M7). A tenant admin configures the IdP through
// the SSO admin service; people then sign in through these public REST routes (a browser redirect
// flow has no typed-operation shape):
//
//	GET  /auth/sso/discover?email=   which sign-in route this address should use
//	GET  /auth/sso/start?tenant=     redirect to the tenant's OIDC provider
//	GET  /auth/sso/callback          the OIDC provider sends the browser back here; a session starts
//	GET  /auth/saml/{tenant}/start, POST .../acs, GET .../metadata   the SAML equivalents
//
// The protocol exchange, the member lookup and the session are internal/signin's; what is here is
// the browser's side: query and form values, the binding cookie, the redirects.
//
// MFA is not asked again after SSO: the IdP is the second factor (as for the other external
// providers). A tenant that enforces SSO refuses password sign-in for everyone but its owner.
package web

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/internal/signin"
)

// SSOSecretKey is the config key a tenant's OIDC client secret is stored under (control.TenantSecretRef).
const SSOSecretKey = "sso.clientSecret"

// redirectTo sends the browser to target. Neither caller passes anything taken from the request:
// the sign-in URL comes from the tenant's configured identity provider and the landing page is
// checked to be on this service's own origin (signin.SameOrigin) — which is why this sets the header
// itself rather than going through http.Redirect with the request.
func redirectTo(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func (h signinRoutes) ssoDiscover(w http.ResponseWriter, r *http.Request) {
	d, err := h.signin.SSODiscover(r.Context(), r.URL.Query().Get("email"))
	if err != nil {
		Error(w, err)
		return
	}
	if !d.Available {
		httpx.WriteJSON(
			w,
			http.StatusOK,
			map[string]any{"data": map[string]any{"ssoAvailable": false}},
		)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"ssoAvailable": true,
		"tenantId":     d.TenantID,
		"protocol":     d.Protocol,
		"startUrl":     d.StartURL,
	}})
}

func (h signinRoutes) ssoStart(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	tenant, err := uuid.Parse(r.URL.Query().Get("tenant"))
	if err != nil {
		Error(w, action.BadRequest("`tenant` must be a tenant id."))
		return
	}
	start, err := h.signin.OIDCStart(r.Context(), tenant)
	if err != nil {
		Error(w, err)
		return
	}
	http.SetCookie(w, ssoBindCookie(start.State, h.cookieSecure))
	redirectTo(w, start.RedirectURL)
}

func (h signinRoutes) ssoCallback(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	q := r.URL.Query()
	// The state is spent whatever happens, so the binding cookie goes with it.
	http.SetCookie(w, clearSSOBindCookie(h.cookieSecure))
	res, err := h.signin.OIDCCallback(r.Context(), signin.OIDCCallbackRequest{
		Code:        q.Get("code"),
		State:       q.Get("state"),
		IdPError:    q.Get("error") != "",
		SameBrowser: ssoBoundToBrowser(r, q.Get("state")),
	}, h.clientOf(r))
	h.finishSSO(w, res, err)
}

// finishSSO sets the session cookies and redirects into the app, or answers the failure.
func (h signinRoutes) finishSSO(w http.ResponseWriter, res *signin.SSOResult, err error) {
	if err != nil {
		Error(w, err)
		return
	}
	h.setSessionCookies(w, res.Grant)
	redirectTo(w, res.Landing)
}

// mountSSO: the discovery and the two sign-in starts share the credential-guessing bucket (each start
// writes a state row and, for OIDC, calls the tenant's identity provider); the callbacks and the
// SAML metadata are answers to a browser or to the IdP and stay on the general bucket.
func mountSSO(r *router.Router, state *State, guard router.Middleware) {
	h := newSigninRoutes(state)
	acc := AccessGroups(r, state)
	guarded := r.Labelled(LabelPublic, guard)
	acc.Public.Get(
		"/auth/saml/{tenant}/metadata",
		h.samlMetadata,
	)
	guarded.Get(
		"/auth/saml/{tenant}/start",
		h.samlStart,
	)
	acc.Public.Post(
		"/auth/saml/{tenant}/acs",
		h.samlACS,
	)
	guarded.Get(
		"/auth/sso/discover",
		h.ssoDiscover,
	)
	guarded.Get(
		"/auth/sso/start",
		h.ssoStart,
	)
	acc.Public.Get(
		"/auth/sso/callback",
		h.ssoCallback,
	)
}

// samlTenant is the tenant in the path of a SAML route; a service that issues no tokens answers 501.
func (h signinRoutes) samlTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	if !h.requireIssuer(w) {
		return uuid.Nil, false
	}
	tenant, err := uuid.Parse(r.PathValue("tenant"))
	if err != nil {
		Error(w, action.BadRequest("The tenant in the path is not a tenant id."))
		return uuid.Nil, false
	}
	return tenant, true
}

// samlMetadata is what an admin registers at the identity provider.
func (h signinRoutes) samlMetadata(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	out, err := h.signin.SAMLMetadata(r.Context(), tenant)
	if err != nil {
		Error(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(out)
}

func (h signinRoutes) samlStart(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	start, err := h.signin.SAMLStart(r.Context(), tenant)
	if err != nil {
		Error(w, err)
		return
	}
	http.SetCookie(w, samlBindCookie(start.State))
	redirectTo(w, start.RedirectURL)
}

// samlACS receives the provider's signed response.
func (h signinRoutes) samlACS(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		Error(w, action.BadRequest("The response is not a form post."))
		return
	}
	relay := r.PostForm.Get("RelayState")
	// The state is spent whatever happens, so the binding cookie goes with it.
	http.SetCookie(w, clearSAMLBindCookie())
	res, err := h.signin.SAMLACS(r.Context(), tenant, relay, r.PostForm.Get("SAMLResponse"),
		samlBoundToBrowser(r, relay), h.clientOf(r))
	h.finishSSO(w, res, err)
}
