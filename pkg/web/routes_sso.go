// Single sign-on over OIDC and SAML (roadmap 115 M7). A tenant admin configures the IdP through
// the SSO admin service; people then sign in through these public REST routes (a browser redirect
// flow has no typed-operation shape):
//
//	GET  /auth/sso/discover?email=        which connection this address signs in through
//	GET  /auth/sso/{connection}/start     redirect to the connection's provider (OIDC or SAML)
//	GET  /auth/sso/callback               every OIDC connection sends the browser back here
//	POST /auth/saml/c/{connection}/acs, GET .../metadata   a SAML connection's endpoints
//
// A database has several connections (roadmap 133). The routes from before connections stay, as
// aliases of the oldest tenant-wide connection of their protocol, until v2:
//
//	GET  /auth/sso/start?tenant=     OIDC start
//	GET  /auth/saml/{tenant}/start, POST .../acs, GET .../metadata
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
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/httpx/router"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"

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
		"ssoAvailable":   true,
		"tenantId":       d.TenantID,
		"protocol":       d.Protocol,
		"connectionId":   d.ConnectionID,
		"connectionName": d.ConnectionName,
		"startUrl":       d.StartURL,
	}})
}

// connection is the enabled connection named in the path; a service that issues no tokens answers 501.
func (h signinRoutes) connection(w http.ResponseWriter, r *http.Request) (*sso.Connection, bool) {
	if !h.requireIssuer(w) {
		return nil, false
	}
	id, err := uuid.Parse(r.PathValue("connection"))
	if err != nil {
		Error(w, action.BadRequest("The connection in the path is not a connection id."))
		return nil, false
	}
	conn, err := h.signin.SSOConnection(r.Context(), id)
	if err != nil {
		Error(w, err)
		return nil, false
	}
	return conn, true
}

// connectionStart begins a sign-in through the connection in the path, whichever its protocol.
func (h signinRoutes) connectionStart(w http.ResponseWriter, r *http.Request) {
	conn, ok := h.connection(w, r)
	if !ok {
		return
	}
	start, err := h.signin.StartSSO(r.Context(), tenantctx.From(r.Context()), conn)
	h.startAt(w, start, err)
}

// startAt binds the sign-in to the browser and sends it to the provider.
func (h signinRoutes) startAt(w http.ResponseWriter, start *signin.SSOStart, err error) {
	if err != nil {
		Error(w, err)
		return
	}
	if start.Protocol == sso.ProviderSAML {
		http.SetCookie(w, samlBindCookie(start.State))
	} else {
		http.SetCookie(w, ssoBindCookie(start.State, h.cookieSecure))
	}
	redirectTo(w, start.RedirectURL)
}

// ssoStart is the OIDC start from before connections: the oldest tenant-wide OIDC connection.
func (h signinRoutes) ssoStart(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	if _, err := uuid.Parse(r.URL.Query().Get("tenant")); err != nil {
		Error(w, action.BadRequest("`tenant` must be a tenant id."))
		return
	}
	conn, err := h.signin.DefaultSSOConnection(r.Context(), sso.ProviderOIDC)
	if err != nil {
		Error(w, err)
		return
	}
	start, err := h.signin.OIDCStart(r.Context(), conn)
	h.startAt(w, start, err)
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
	guarded.Get(
		"/auth/sso/{connection}/start",
		h.connectionStart,
	)
	acc.Public.Get(
		"/auth/saml/c/{connection}/metadata",
		h.connectionSAMLMetadata,
	)
	acc.Public.Post(
		"/auth/saml/c/{connection}/acs",
		h.connectionSAMLACS,
	)
}

// samlTenant is the tenant in the path of a SAML route from before connections and the connection it
// stands for (the oldest tenant-wide SAML one); a service that issues no tokens answers 501.
func (h signinRoutes) samlTenant(
	w http.ResponseWriter,
	r *http.Request,
) (uuid.UUID, *sso.Connection, bool) {
	if !h.requireIssuer(w) {
		return uuid.Nil, nil, false
	}
	tenant, err := uuid.Parse(r.PathValue("tenant"))
	if err != nil {
		Error(w, action.BadRequest("The tenant in the path is not a tenant id."))
		return uuid.Nil, nil, false
	}
	conn, err := h.signin.DefaultSSOConnection(r.Context(), sso.ProviderSAML)
	if err != nil {
		Error(w, err)
		return uuid.Nil, nil, false
	}
	return tenant, conn, true
}

// samlMetadata is what an admin registers at the identity provider.
func (h signinRoutes) samlMetadata(w http.ResponseWriter, r *http.Request) {
	tenant, conn, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	h.writeSAMLMetadata(w, r, tenant, conn)
}

func (h signinRoutes) connectionSAMLMetadata(w http.ResponseWriter, r *http.Request) {
	conn, ok := h.connection(w, r)
	if !ok {
		return
	}
	h.writeSAMLMetadata(w, r, tenantctx.From(r.Context()), conn)
}

func (h signinRoutes) writeSAMLMetadata(
	w http.ResponseWriter,
	r *http.Request,
	tenant uuid.UUID,
	conn *sso.Connection,
) {
	out, err := h.signin.SAMLMetadata(r.Context(), tenant, conn)
	if err != nil {
		Error(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	_, _ = w.Write(out)
}

func (h signinRoutes) samlStart(w http.ResponseWriter, r *http.Request) {
	tenant, conn, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	start, err := h.signin.SAMLStart(r.Context(), tenant, conn)
	h.startAt(w, start, err)
}

// samlACS receives the provider's signed response.
func (h signinRoutes) samlACS(w http.ResponseWriter, r *http.Request) {
	tenant, conn, ok := h.samlTenant(w, r)
	if !ok {
		return
	}
	h.receiveSAML(w, r, tenant, conn)
}

func (h signinRoutes) connectionSAMLACS(w http.ResponseWriter, r *http.Request) {
	conn, ok := h.connection(w, r)
	if !ok {
		return
	}
	h.receiveSAML(w, r, tenantctx.From(r.Context()), conn)
}

func (h signinRoutes) receiveSAML(
	w http.ResponseWriter,
	r *http.Request,
	tenant uuid.UUID,
	conn *sso.Connection,
) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		Error(w, action.BadRequest("The response is not a form post."))
		return
	}
	relay := r.PostForm.Get("RelayState")
	// The state is spent whatever happens, so the binding cookie goes with it.
	http.SetCookie(w, clearSAMLBindCookie())
	res, err := h.signin.SAMLACS(r.Context(), tenant, conn, signin.SAMLResponse{
		RelayState:  relay,
		Response:    r.PostForm.Get("SAMLResponse"),
		SameBrowser: samlBoundToBrowser(r, relay),
	}, h.clientOf(r))
	h.finishSSO(w, res, err)
}
