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
func clientOf(r *http.Request, state *State) signin.Client {
	return signin.Client{
		IP:        clientIP(r, state),
		UserAgent: r.UserAgent(),
	}
}

// requireIssuer answers 501 and returns false on a service that holds no signing key.
func requireIssuer(w http.ResponseWriter, state *State) bool {
	if state.CanIssueTokens() {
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
func login(w http.ResponseWriter, r *http.Request, state *State) {
	// Checked before the credentials, so a non-issuer never acts as a password oracle.
	if !requireIssuer(w, state) {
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
	out, err := state.Signin().Login(r.Context(), signin.LoginRequest{
		Email:    body.Email,
		Password: body.Password,
		TenantID: body.TenantID,
	}, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeOutcome(w, state, out)
}

// writeOutcome answers a sign-in: the session (cookies and token), or the step it still needs.
func writeOutcome(w http.ResponseWriter, state *State, out *signin.Outcome) {
	switch {
	case out.Session != nil:
		writeGrant(w, state, out.Session)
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
func setSessionCookies(w http.ResponseWriter, state *State, g *signin.Grant) {
	sessionCookie, csrfCookie := SessionCookies(
		g.Token,
		uuid.New().String(),
		int(g.TTLSeconds),
		state.CookieSecure,
	)
	http.SetCookie(w, sessionCookie)
	http.SetCookie(w, csrfCookie)
	http.SetCookie(
		w,
		sessionStartedAtCookie(g.StartedAt.Unix(), int64(g.AbsoluteMaxSeconds), state.CookieSecure),
	)
}

// writeGrant sets the cookies and answers {token, tenantId} (plus the recovery codes shown once when
// a required-MFA setup finishes the sign-in).
func writeGrant(w http.ResponseWriter, state *State, g *signin.Grant) {
	setSessionCookies(w, state, g)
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
func changePassword(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body changePasswordBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := state.Signin().
		ChangePassword(r.Context(), RC(r), body.CurrentPassword, body.NewPassword, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeGrant(w, state, g)
}

func logout(w http.ResponseWriter, r *http.Request, state *State) {
	// Ending the browser's session on the server too (not just dropping the cookie) means a copied
	// token stops working. Best effort: with no valid session there is nothing to end.
	if rc, aerr := authenticate(r.Context(), state, r); aerr == nil {
		state.Signin().EndSession(r.Context(), rc)
	}
	session, csrf, startedAt := clearSessionCookies(state.CookieSecure)
	http.SetCookie(w, session)
	http.SetCookie(w, csrf)
	http.SetCookie(w, startedAt)
	w.WriteHeader(http.StatusNoContent)
}

// me returns identity + roles for the caller's own token, and opportunistically slides the
// session forward (see tryRefreshSession) — the frontend's only way to know "am I an admin" for
// UI gating, since roles are never encoded on the JWT itself.
func me(w http.ResponseWriter, r *http.Request, state *State) {
	rc := RC(r)
	email := nullableString(state.Signin().OwnEmail(r.Context(), rc))
	tryRefreshSession(w, r, state, rc)

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"userId": nullableString(
			rc.UserID,
		),
		"tenantId": rc.TenantID,
		"email":    email,
		"roles":    rc.Roles,
	}})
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
func tryRefreshSession(
	w http.ResponseWriter,
	r *http.Request,
	state *State,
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

	renewal, ok := state.Signin().Renew(r.Context(), rc, time.Unix(startedAt, 0))
	if !ok {
		return
	}
	session, csrf := SessionCookies(
		renewal.Token,
		csrfCookie.Value,
		int(renewal.TTLSeconds),
		state.CookieSecure,
	)
	http.SetCookie(w, session)
	http.SetCookie(w, csrf)
}

// issueToken mints a fresh, short-lived Bearer token for the caller's own identity — for a
// browser caller that needs to authenticate to a service which only speaks Bearer and has no
// cookie of its own to send (e.g. a separate gateway deployment). Additionally CSRF-gated
// despite being a GET, since it mints a credential.
func issueToken(w http.ResponseWriter, r *http.Request, state *State) {
	if !state.CanIssueTokens() {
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
	token, err := state.Signin().IssueToken(r.Context(), rc)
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
	wrap := func(h func(http.ResponseWriter, *http.Request, *State)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, state) }
	}
	acc := AccessGroups(r, state)
	guarded := r.Labelled(LabelPublic, guard)
	guarded.Post("/auth/login", wrap(login))
	guarded.Post("/auth/login/mfa", wrap(loginMFA))
	guarded.Post("/auth/login/webauthn/options", wrap(loginWebAuthnOptions))
	guarded.Post("/auth/login/webauthn", wrap(loginWebAuthn))
	guarded.Post("/auth/login/passkey/options", wrap(passkeyOptions))
	guarded.Post("/auth/login/passkey", wrap(passkeyLogin))
	acc.Public.Post("/auth/mfa/setup", wrap(mfaSetup))
	acc.Public.Post("/auth/mfa/setup/confirm", wrap(mfaSetupConfirm))
	acc.Public.Post("/auth/mfa/webauthn/setup/options", wrap(webauthnSetupOptions))
	acc.Public.Post("/auth/mfa/webauthn/setup/confirm", wrap(webauthnSetupConfirm))
	acc.Public.Post("/auth/logout", wrap(logout))
	acc.Authenticated.Post("/auth/password", wrap(changePassword))
	acc.Authenticated.Get("/auth/me", wrap(me))
	guarded.Post("/auth/invitations/lookup", wrap(lookupInvitation))
	guarded.Post("/auth/invitations/accept", wrap(acceptInvitation))
	guarded.Post("/auth/password/forgot", wrap(forgotPassword))
	guarded.Post("/auth/password/reset", wrap(resetPassword))
	guarded.Post("/auth/workspace-deletion/cancel", wrap(cancelWorkspaceDeletion))
	acc.Authenticated.Get("/auth/token", wrap(issueToken))
}
