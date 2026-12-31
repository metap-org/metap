// The /auth routes: signing in (password, then MFA when it applies), signing up, signing out, and
// what a signed-in caller asks about its own session. Single sign-on is in routes_sso.go.
package web

import (
	"net/http"
	"strconv"
	"time"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/internal/signin"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/web/middleware"
)

type loginBody struct {
	Email    string     `json:"email"`
	Password string     `json:"password"`
	TenantID *uuid.UUID `json:"tenantId,omitempty"`
}

// clientOf is where the request came from, for the session row.
func (h signinRoutes) clientOf(r *http.Request) signin.Client {
	return signin.Client{
		IP:        httpx.ClientIP(r, h.proxies),
		UserAgent: r.UserAgent(),
	}
}

// requireIssuer answers 501 and returns false on a service that holds no signing key.
func (h signinRoutes) requireIssuer(w http.ResponseWriter) bool {
	if h.issuer {
		return true
	}
	Error(
		w,
		action.NewError(
			http.StatusNotImplemented,
			errcode.NotTokenIssuer,
			ErrNotTokenIssuer.Error(),
		),
	)
	return false
}

// login signs a person in (roadmap 113): see signin.Service.Login. A person in several tenants with
// none asked for gets the list back instead of a session ({selectTenant: true, tenants}) and posts
// again with tenantId.
func (h signinRoutes) login(w http.ResponseWriter, r *http.Request) {
	// Checked before the credentials, so a non-issuer never acts as a password oracle.
	if !h.requireIssuer(w) {
		return
	}
	var body loginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	// A front proxy that resolved the tenant from the host (a tenancy service's /tenant/resolve) passes it
	// as X-Tenant-ID; the body wins when both are there. The header grants nothing the body could not.
	if body.TenantID == nil {
		if id, err := uuid.Parse(r.Header.Get("X-Tenant-ID")); err == nil {
			body.TenantID = &id
		}
	}
	out, err := h.signin.Login(r.Context(), signin.LoginRequest{
		Email:    body.Email,
		Password: body.Password,
		TenantID: body.TenantID,
	}, h.clientOf(r))
	if err != nil {
		Error(w, err)
		return
	}
	h.writeOutcome(w, out)
}

// writeOutcome answers a sign-in: the session (cookies and token), or the step it still needs.
func (h signinRoutes) writeOutcome(w http.ResponseWriter, out *signin.Outcome) {
	switch {
	case out.Session != nil:
		h.writeGrant(w, out.Session)
	case out.MFARequired != nil:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"mfaRequired": true,
			"mfaToken":    out.MFARequired.Token,
			"tenantId":    out.MFARequired.TenantID,
			"mfaMethods":  out.MFARequired.Methods,
		}})
	case out.MFASetupRequired != nil:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"mfaSetupRequired": true,
			"mfaToken":         out.MFASetupRequired.Token,
			"tenantId":         out.MFASetupRequired.TenantID,
		}})
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
			"selectTenant": true, "tenants": membershipsJSON(out.SelectTenant),
		}})
	}
}

func membershipsJSON(ms []identity.Membership) []map[string]any {
	out := make([]map[string]any, len(ms))
	for i, m := range ms {
		out[i] = map[string]any{"tenantId": m.TenantID, "name": nullableString(m.TenantName)}
	}
	return out
}

// setSessionCookies sets the session, CSRF and started-at cookies that carry a Grant.
func (h signinRoutes) setSessionCookies(w http.ResponseWriter, g *signin.Grant) {
	sessionCookie, csrfCookie := SessionCookies(
		g.Token,
		uuid.New().String(),
		int(g.TTLSeconds),
		h.cookieSecure,
	)
	http.SetCookie(w, sessionCookie)
	http.SetCookie(w, csrfCookie)
	http.SetCookie(
		w,
		sessionStartedAtCookie(g.StartedAt.Unix(), int64(g.AbsoluteMaxSeconds), h.cookieSecure),
	)
}

// writeGrant sets the cookies and answers {token, tenantId} (plus the recovery codes shown once when
// a required-MFA setup finishes the sign-in).
func (h signinRoutes) writeGrant(w http.ResponseWriter, g *signin.Grant) {
	h.setSessionCookies(w, g)
	data := map[string]any{"token": g.Token, "tenantId": g.TenantID}
	if g.RecoveryCodes != nil {
		data["recoveryCodes"] = g.RecoveryCodes
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

type changePasswordBody struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

// changePassword sets the caller's own password. It revokes every session of the person
// (all tenants, all devices) and hands this one a fresh session — REST because of that cookie.
func (h signinRoutes) changePassword(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	var body changePasswordBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := h.signin.
		ChangePassword(r.Context(), RC(r), body.CurrentPassword, body.NewPassword, h.clientOf(r))
	if err != nil {
		Error(w, err)
		return
	}
	h.writeGrant(w, g)
}

func (h signinRoutes) logout(w http.ResponseWriter, r *http.Request) {
	// Ending the browser's session on the server too (not just dropping the cookie) means a copied
	// token stops working. Best effort: with no valid session there is nothing to end.
	if rc, aerr := h.authenticate(r.Context(), r); aerr == nil {
		h.signin.EndSession(withCaller(r, rc).Context(), rc)
	}
	session, csrf, startedAt := clearSessionCookies(h.cookieSecure)
	http.SetCookie(w, session)
	http.SetCookie(w, csrf)
	http.SetCookie(w, startedAt)
	w.WriteHeader(http.StatusNoContent)
}

// me returns identity + roles for the caller's own token, and opportunistically slides the
// session forward (see tryRefreshSession) — the frontend's only way to know "am I an admin" for
// UI gating, since roles are never encoded on the JWT itself.
func (h signinRoutes) me(w http.ResponseWriter, r *http.Request) {
	rc := RC(r)
	email := nullableString(h.signin.OwnEmail(r.Context(), rc))
	h.tryRefreshSession(w, r, rc)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"userId": nullableString(
			rc.UserID,
		),
		"tenantId":    rc.TenantID,
		"email":       email,
		"roles":       append([]string{}, rc.Roles...),
		"scopedRoles": ownScopedRoles(rc),
	}})
}

// ownScopedRoles is the roles the caller was assigned only inside a scope, [] when there are none.
func ownScopedRoles(rc *permission.RequestContext) []map[string]string {
	granted := rc.GrantedScopedRoles
	if granted == nil {
		granted = rc.ScopedRoles
	}
	out := make([]map[string]string, 0, len(granted))
	for _, sr := range granted {
		out = append(out, map[string]string{
			"role":      sr.Role,
			"scopeType": sr.ScopeType,
			"scopeId":   sr.ScopeID,
		})
	}
	return out
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// tryRefreshSession is the sliding-session Part B: a cookie-authenticated caller still inside
// auth.sessionAbsoluteMaxSeconds of their original login gets a fresh auth.sessionTtlSeconds
// window on every /auth/me poll. Writes new Set-Cookie headers directly on success; does
// nothing on any of the several reasons not to refresh (no session cookie, no
// session_started_at, already past the absolute cap, parse failure) — me must keep answering
// identity/roles regardless.
//
// Only a request the cookie itself authenticated is refreshed. An Authorization header wins over
// the cookie in authenticate, so with both present rc is the header's caller — an API key's
// service account, or another member's token — and re-minting the cookie from it would quietly
// turn the browser's session into that caller's.
func (h signinRoutes) tryRefreshSession(
	w http.ResponseWriter,
	r *http.Request,
	rc *permission.RequestContext,
) {
	if r.Header.Get(standard.HeaderAuthorization) != "" {
		return
	}
	sessionCookie, err := r.Cookie(httpx.SessionCookieName)
	if err != nil || sessionCookie.Value == "" {
		return
	}
	startedAtCookie, err := r.Cookie(sessionStartedAtCookieName)
	if err != nil {
		return
	}
	startedAt, err := strconv.ParseInt(startedAtCookie.Value, 10, 64)
	if err != nil {
		return
	}
	csrfCookie, err := r.Cookie(httpx.CSRFCookieName)
	if err != nil {
		return
	}

	renewal, ok := h.signin.Renew(r.Context(), rc, time.Unix(startedAt, 0))
	if !ok {
		return
	}
	session, csrf := SessionCookies(
		renewal.Token,
		csrfCookie.Value,
		int(renewal.TTLSeconds),
		h.cookieSecure,
	)
	http.SetCookie(w, session)
	http.SetCookie(w, csrf)
}

// issueToken mints a fresh, short-lived Bearer token for the caller's own identity — for a
// browser caller that needs to authenticate to a service which only speaks Bearer and has no
// cookie of its own to send (e.g. a separate gateway deployment). Additionally CSRF-gated
// despite being a GET, since it mints a credential.
func (h signinRoutes) issueToken(w http.ResponseWriter, r *http.Request) {
	if !h.issuer {
		Error(
			w,
			action.NewError(
				http.StatusNotImplemented,
				errcode.NotTokenIssuer,
				ErrNotTokenIssuer.Error(),
			),
		)
		return
	}
	rc := RC(r)
	if !credentialIssuingRequestAllowed(r) {
		Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.Unauthorized,
				"Missing or invalid CSRF token.",
			),
		)
		return
	}
	token, err := h.signin.IssueToken(r.Context(), rc)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]string{"token": token}})
}

// authGuard is the stricter per-IP bucket the routes someone guessing credentials, codes or tokens
// would hammer share (a guesser cannot multiply the allowance by spreading over routes). The account
// lockout counts per identity; this counts per source, so one address cannot walk through many
// identities or many reset tokens either. One instance, so every route that uses it shares it.
func authGuard(state *State) router.Middleware {
	cfg := state.Config.Current()
	return middleware.RateLimitBehind(
		time.Duration(cfg.GetU64(config.HTTPAuthRateLimitPerMs))*time.Millisecond,
		int(cfg.GetU64(config.HTTPAuthRateLimitBurst)),
		state.TrustedProxies,
	)
}

func mountAuth(r *router.Router, state *State, guard router.Middleware) {
	h := newSigninRoutes(state)
	acc := AccessGroups(r, state)
	guarded := r.Labelled(LabelPublic, guard)
	own := r.Labelled(LabelPublic, guard, ownSignIn(state))
	own.Post("/auth/login", h.login)
	own.Post("/auth/login/mfa", h.loginMFA)
	own.Post("/auth/login/webauthn/options", h.loginWebAuthnOptions)
	own.Post("/auth/login/webauthn", h.loginWebAuthn)
	own.Post("/auth/login/passkey/options", h.passkeyOptions)
	own.Post("/auth/login/passkey", h.passkeyLogin)
	acc.Public.Post("/auth/mfa/setup", h.mfaSetup)
	acc.Public.Post("/auth/mfa/setup/confirm", h.mfaSetupConfirm)
	acc.Public.Post("/auth/mfa/webauthn/setup/options", h.webauthnSetupOptions)
	acc.Public.Post("/auth/mfa/webauthn/setup/confirm", h.webauthnSetupConfirm)
	acc.Public.Post("/auth/logout", h.logout)
	acc.Authenticated.Post("/auth/password", h.changePassword)
	acc.Authenticated.Get("/auth/me", h.me)
	guarded.Post("/auth/invitations/lookup", h.lookupInvitation)
	own.Post("/auth/invitations/accept", h.acceptInvitation)
	own.Post("/auth/password/forgot", h.forgotPassword)
	own.Post("/auth/password/reset", h.resetPassword)
	guarded.Post("/auth/workspace-deletion/cancel", h.cancelWorkspaceDeletion)
	acc.Authenticated.Get("/auth/token", h.issueToken)
}
