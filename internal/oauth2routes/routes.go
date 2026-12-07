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
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"

	"github.com/metap-org/metap/pkg/web"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/httpx/router"

	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// oauthAccessTokenTTLSeconds: no config key for this yet (oauthserver's own doc comment flags it
// as a follow-up alongside client_credentials) — 1 hour matches the platform's own
// pre-config-tiers session TTL default.
const oauthAccessTokenTTLSeconds = 3600

// percentEncode is RFC 3986's unreserved-set percent-encoding — net/url's QueryEscape/ PathEscape
// each use a different, not-quite-matching escaping rule (QueryEscape turns a space into "+", not
// "%20").
func percentEncode(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch {
		case b >= 'A' && b <= 'Z',
			b >= 'a' && b <= 'z',
			b >= '0' && b <= '9',
			b == '-',
			b == '_',
			b == '.',
			b == '~':
			out.WriteByte(b)
		default:
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

func withQuerySep(redirectURI string) string {
	if strings.Contains(redirectURI, "?") {
		return "&"
	}
	return "?"
}

// issueAuthorizationCode builds the redirect_uri?code=...&state=... target every successful
// authorization ends on — shared by authorize's "already consented, skip the screen" path and
// authorizeDecision's "just approved" path so the two can't drift.
func issueAuthorizationCode(
	ctx context.Context,
	state *web.State,
	clientID, tenantID, userID uuid.UUID,
	redirectURI, scope string,
	codeChallenge, codeChallengeMethod, clientState *string,
) (string, error) {
	_, rawCode, err := oauthserver.CreateAuthorizationCode(
		ctx,
		state.Pool,
		oauthserver.CreateCodeInput{
			ClientID:            clientID,
			TenantID:            tenantID,
			UserID:              userID,
			RedirectURI:         redirectURI,
			Scope:               scope,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: codeChallengeMethod,
		},
	)
	if err != nil {
		return "", err
	}
	redirectTo := redirectURI + withQuerySep(redirectURI) + "code=" + percentEncode(rawCode)
	if clientState != nil {
		redirectTo += "&state=" + percentEncode(*clientState)
	}
	return redirectTo, nil
}

func deniedRedirect(redirectURI string, clientState *string) string {
	redirectTo := redirectURI + withQuerySep(redirectURI) + "error=access_denied"
	if clientState != nil {
		redirectTo += "&state=" + percentEncode(*clientState)
	}
	return redirectTo
}

func consentPageHTML(clientName, scope string, requestID uuid.UUID) string {
	tokens := oauthserver.ScopeTokens(scope)
	var scopeList strings.Builder
	if len(tokens) == 0 {
		scopeList.WriteString("<li>(no specific permissions requested)</li>")
	} else {
		for _, t := range tokens {
			scopeList.WriteString("<li>" + html.EscapeString(t) + "</li>")
		}
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Authorize application</title>
<style>
  body { font-family: system-ui, sans-serif; max-width: 32rem; margin: 4rem auto; padding: 0 1rem; color: #1a1a1a; }
  h1 { font-size: 1.25rem; }
  ul { background: #f5f5f5; border-radius: 0.5rem; padding: 1rem 1rem 1rem 2rem; }
  .actions { margin-top: 1.5rem; display: flex; gap: 0.75rem; }
  button { font-size: 1rem; padding: 0.5rem 1.25rem; border-radius: 0.375rem; border: 1px solid #ccc; cursor: pointer; }
  #approve { background: #111827; color: #fff; border-color: #111827; }
  #error { color: #b91c1c; margin-top: 1rem; }
</style>
</head>
<body>
  <h1>%s is requesting access to your account</h1>
  <p>This application would like to:</p>
  <ul>%s</ul>
  <div class="actions">
    <button id="approve" type="button">Approve</button>
    <button id="deny" type="button">Deny</button>
  </div>
  <p id="error" hidden></p>
  <script>
    function csrfToken() {
      const m = document.cookie.match(/(?:^|; )metap_csrf=([^;]*)/);
      return m ? decodeURIComponent(m[1]) : "";
    }
    async function decide(approve) {
      try {
        const res = await fetch("/oauth/authorize/decision", {
          method: "POST",
          credentials: "include",
          headers: { "content-type": standard.MediaTypeJSON, "x-csrf-token": csrfToken() },
          body: JSON.stringify({ requestId: "%s", approve: approve }),
        });
        const body = await res.json();
        if (res.ok && body.redirectTo) {
          window.location.href = body.redirectTo;
          return;
        }
        throw new Error((body.error && body.error.message) || "request failed");
      } catch (e) {
        const el = document.getElementById("error");
        el.hidden = false;
        el.textContent = "Something went wrong: " + e.message;
      }
    }
    document.getElementById("approve").addEventListener("click", () => decide(true));
    document.getElementById("deny").addEventListener("click", () => decide(false));
  </script>
</body>
</html>`, html.EscapeString(clientName), scopeList.String(), requestID)
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func authorizeOAuth2(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	q := r.URL.Query()
	if q.Get("response_type") != "code" {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthUnsupportedResponseType,
				"Only response_type=code is supported.",
			),
		)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	userID, err := uuid.Parse(rc.UserID)
	if err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.Unauthorized,
				"A user session is required to authorize a client.",
			),
		)
		return
	}
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	scope := q.Get("scope")
	clientState := nilIfEmpty(q.Get("state"))
	codeChallenge := nilIfEmpty(q.Get("code_challenge"))
	codeChallengeMethod := nilIfEmpty(q.Get("code_challenge_method"))

	withSecret, err := oauthserver.GetClientByClientID(r.Context(), state.Pool, clientID)
	if err != nil {
		web.Error(w, err)
		return
	}
	if withSecret == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidClient,
				"Unknown client_id.",
			),
		)
		return
	}
	client := withSecret.Client
	if client.RevokedAt != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidClient,
				"This client has been revoked.",
			),
		)
		return
	}
	if client.TenantID != uuid.Nil && client.TenantID != tenantID {
		web.Error(
			w,
			action.NewError(
				http.StatusForbidden,
				errcode.OAuthInvalidClient,
				"This client does not belong to your tenant.",
			),
		)
		return
	}
	registered := false
	for _, u := range client.RedirectURIs {
		if u == redirectURI {
			// Rebind redirectURI to the trusted, pre-registered copy rather than the raw query
			// value it happens to equal — every later use (including the eventual
			// http.Redirect) then flows from this client's own config, not from request input,
			// which is what actually breaks the taint path a static analyzer follows (equality
			// against an allowlist entry doesn't, on its own, make the analyzer stop treating the
			// original query value as tainted).
			redirectURI = u
			registered = true
			break
		}
	}
	if !registered {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"redirect_uri is not registered for this client.",
			),
		)
		return
	}
	if codeChallengeMethod != nil && *codeChallengeMethod != "S256" {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"Only code_challenge_method=S256 is supported.",
			),
		)
		return
	}
	if !client.IsConfidential && codeChallenge == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"code_challenge (PKCE) is required for a public client.",
			),
		)
		return
	}
	if !oauthserver.ScopeIsSubset(scope, strings.Join(client.AllowedScopes, " ")) {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidScope,
				"Requested scope exceeds what this client is allowed to request.",
			),
		)
		return
	}

	consentedScope, hasConsent, err := oauthserver.GetConsentScope(
		r.Context(),
		state.Pool,
		client.ID,
		userID,
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	alreadyConsented := hasConsent && oauthserver.ScopeIsSubset(scope, consentedScope)

	if alreadyConsented {
		redirectTo, err := issueAuthorizationCode(
			r.Context(),
			state,
			client.ID,
			tenantID,
			userID,
			redirectURI,
			scope,
			codeChallenge,
			codeChallengeMethod,
			clientState,
		)
		if err != nil {
			web.Error(w, err)
			return
		}
		// False positive below: redirectURI (what issueAuthorizationCode builds redirectTo
		// from) was already checked a few lines above against client.RedirectURIs — an
		// exact-match allowlist of this OAuth2 client's own pre-registered redirect URIs, not
		// an unconstrained echo of request input. Standard RFC 6749 authorization_code redirect
		// validation, the same allowlist pattern the rule's own message recommends.
		http.Redirect(
			w,
			r,
			redirectTo,
			http.StatusFound,
		) // nosemgrep: go.lang.security.injection.open-redirect.open-redirect codeql[go/unvalidated-url-redirection]
		return
	}

	pending, err := oauthserver.CreatePendingAuthorization(
		r.Context(),
		state.Pool,
		oauthserver.CreatePendingAuthorizationInput{
			ClientID:            client.ID,
			TenantID:            tenantID,
			UserID:              userID,
			RedirectURI:         redirectURI,
			Scope:               scope,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: codeChallengeMethod,
			ClientState:         clientState,
		},
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	w.Header().Set(standard.HeaderContentType, "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(consentPageHTML(client.Name, scope, pending.ID)))
}

type oauthDecisionBody struct {
	RequestID uuid.UUID `json:"requestId"`
	Approve   bool      `json:"approve"`
}

// authorizeDecision is the consent page's approve/deny action. Requires the same live session
// that saw the consent screen — ConsumePendingAuthorization matches tenantID/userID in its own
// query, so a pending authorization created for one user can't be decided by another, even
// within the same tenant.
func authorizeDecision(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	var body oauthDecisionBody
	if !web.DecodeJSONBody(w, r, &body) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	userID, err := uuid.Parse(rc.UserID)
	if err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.Unauthorized,
				"A user session is required.",
			),
		)
		return
	}

	// tenantID/userID are matched inside the query itself — a pending request belonging to a
	// different user in the same tenant comes back as nil here, the same as an unknown/expired
	// id, rather than a distinguishable error.
	pending, err := oauthserver.ConsumePendingAuthorization(
		r.Context(),
		state.Pool,
		body.RequestID,
		tenantID,
		userID,
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	if pending == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"This authorization request has expired or was already decided. Please start over.",
			),
		)
		return
	}

	if !body.Approve {
		web.WriteJSON(
			w,
			http.StatusOK,
			map[string]any{"redirectTo": deniedRedirect(pending.RedirectURI, pending.ClientState)},
		)
		return
	}

	if err := oauthserver.RecordConsent(
		r.Context(),
		state.Pool,
		tenantID,
		pending.ClientID,
		userID,
		pending.Scope,
	); err != nil {
		web.Error(w, err)
		return
	}
	redirectTo, err := issueAuthorizationCode(
		r.Context(),
		state,
		pending.ClientID,
		tenantID,
		userID,
		pending.RedirectURI,
		pending.Scope,
		pending.CodeChallenge,
		pending.CodeChallengeMethod,
		pending.ClientState,
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"redirectTo": redirectTo})
}

// extractClientAuth reads client_id/client_secret from Authorization: Basic (RFC 6749 §2.3.1's
// preferred form) first, falling back to form fields — real client libraries use either.
func extractClientAuth(r *http.Request) (string, string, bool) {
	if header := r.Header.Get(standard.HeaderAuthorization); header != "" {
		if b64, ok := strings.CutPrefix(header, "Basic "); ok {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				if id, secret, found := strings.Cut(string(decoded), ":"); found {
					return id, secret, true
				}
			}
		}
	}
	id, secret := r.FormValue("client_id"), r.FormValue("client_secret")
	if id != "" && secret != "" {
		return id, secret, true
	}
	return "", "", false
}

func authenticateOAuthClient(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	clientID, clientSecret string,
) (*oauthserver.ClientWithSecret, bool) {
	client, err := oauthserver.GetClientByClientID(r.Context(), state.Pool, clientID)
	if err != nil {
		web.Error(w, err)
		return nil, false
	}
	if client == nil {
		web.Error(
			w,
			action.NewError(http.StatusUnauthorized, errcode.OAuthInvalidClient, "Unknown client."),
		)
		return nil, false
	}
	if !oauthserver.VerifyClientSecret(client, clientSecret) {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.OAuthInvalidClient,
				"Invalid client credentials.",
			),
		)
		return nil, false
	}
	return client, true
}

// oauthTokenResponse is RFC 6749 §5.1's exact response shape — no {"data": ...} envelope, a
// deliberate exception to this package's own REST convention everywhere else, because a real
// OAuth2 client library parses this response against the spec's shape, not this platform's.
type oauthTokenResponse struct {
	AccessToken  string  `json:"access_token"`
	TokenType    string  `json:"token_type"`
	ExpiresIn    uint64  `json:"expires_in"`
	RefreshToken *string `json:"refresh_token,omitempty"`
	Scope        string  `json:"scope"`
}

func tokenEndpoint(w http.ResponseWriter, r *http.Request, state *web.State) {
	if err := r.ParseForm(); err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"Invalid request body.",
			),
		)
		return
	}
	clientIDStr, clientSecret, ok := extractClientAuth(r)
	if !ok {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.OAuthInvalidClient,
				"Client authentication is required.",
			),
		)
		return
	}
	client, ok := authenticateOAuthClient(w, r, state, clientIDStr, clientSecret)
	if !ok {
		return
	}
	if client.Client.RevokedAt != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.OAuthInvalidClient,
				"This client has been revoked.",
			),
		)
		return
	}

	switch r.FormValue("grant_type") {
	case "authorization_code":
		authorizationCodeGrant(w, r, state, client)
	case "refresh_token":
		refreshTokenGrant(w, r, state, client)
	case "client_credentials":
		clientCredentialsGrant(w, r, state, client)
	default:
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthUnsupportedGrantType,
				"Only authorization_code, refresh_token, and client_credentials are supported.",
			),
		)
	}
}

// clientCredentialsGrant is RFC 6749 §4.4 — no resource owner in the loop, the client acts as
// itself. Mints a token for client.ServiceUserID (eagerly provisioned at
// POST /admin/oauth/clients time, nil only for a client registered before this grant existed)
// rather than any particular tenant user. No refresh token is issued (§4.4.3) — the client
// already holds its own long-lived credential and can request a fresh access token the same way
// at any time.
func clientCredentialsGrant(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	client *oauthserver.ClientWithSecret,
) {
	if !client.Client.IsConfidential {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthUnauthorizedClient,
				"client_credentials requires a confidential client.",
			),
		)
		return
	}
	if client.Client.ServiceUserID == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthUnauthorizedClient,
				"This client has no service account provisioned; re-register it to use client_credentials.",
			),
		)
		return
	}
	requestedScope := ""
	allowedScope := strings.Join(client.Client.AllowedScopes, " ")
	if !oauthserver.ScopeIsSubset(requestedScope, allowedScope) {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidScope,
				"Requested scope exceeds what this client is allowed to request.",
			),
		)
		return
	}
	accessToken, err := state.MintOAuthToken(
		tenantctx.Or(r.Context(), client.Client.TenantID),
		*client.Client.ServiceUserID,
		oauthAccessTokenTTLSeconds,
		requestedScope,
		client.Client.ClientID,
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	web.WriteJSON(w, http.StatusOK, oauthTokenResponse{
		AccessToken: accessToken,
		TokenType:   "Bearer",
		ExpiresIn:   oauthAccessTokenTTLSeconds,
		Scope:       requestedScope,
	})
}

func authorizationCodeGrant(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	client *oauthserver.ClientWithSecret,
) {
	code, redirectURI := r.FormValue("code"), r.FormValue("redirect_uri")
	if code == "" || redirectURI == "" {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"code and redirect_uri are required.",
			),
		)
		return
	}

	record, err := oauthserver.ConsumeAuthorizationCode(
		r.Context(),
		state.Pool,
		code,
		client.Client.ID,
		redirectURI,
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	if record == nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidGrant,
				"Invalid, expired, or already-used authorization code.",
			),
		)
		return
	}

	// authorize's own check already refuses a public client no code_challenge, so reaching here
	// with record.CodeChallenge unset means the client is confidential and simply chose not to
	// use PKCE, which RFC 7636 allows.
	if record.CodeChallenge != nil {
		verifier := r.FormValue("code_verifier")
		if verifier == "" {
			web.Error(
				w,
				action.NewError(
					http.StatusBadRequest,
					errcode.OAuthInvalidGrant,
					"code_verifier is required for this authorization code.",
				),
			)
			return
		}
		if !oauthserver.VerifyPKCE(verifier, *record.CodeChallenge) {
			web.Error(
				w,
				action.NewError(
					http.StatusBadRequest,
					errcode.OAuthInvalidGrant,
					"code_verifier does not match code_challenge.",
				),
			)
			return
		}
	}

	accessToken, err := state.MintOAuthToken(
		tenantctx.Or(r.Context(), record.TenantID),
		record.UserID,
		oauthAccessTokenTTLSeconds,
		record.Scope,
		client.Client.ClientID,
	)
	if err != nil {
		web.Error(w, err)
		return
	}

	tx, err := state.Pool.Begin(r.Context())
	if err != nil {
		web.Error(w, err)
		return
	}
	_, rawRefresh, err := oauthserver.CreateRefreshToken(
		r.Context(),
		tx,
		oauthserver.CreateRefreshInput{
			ClientID: client.Client.ID,
			TenantID: tenantctx.Or(r.Context(), record.TenantID),
			UserID:   record.UserID,
			Scope:    record.Scope,
		},
	)
	if err != nil {
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		web.Error(w, err)
		return
	}

	web.WriteJSON(w, http.StatusOK, oauthTokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    oauthAccessTokenTTLSeconds,
		RefreshToken: &rawRefresh,
		Scope:        record.Scope,
	})
}

func refreshTokenGrant(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	client *oauthserver.ClientWithSecret,
) {
	rawRefresh := r.FormValue("refresh_token")
	if rawRefresh == "" {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"refresh_token is required.",
			),
		)
		return
	}

	tx, err := state.Pool.Begin(r.Context())
	if err != nil {
		web.Error(w, err)
		return
	}
	outcome, err := oauthserver.ConsumeRefreshToken(r.Context(), tx, rawRefresh, client.Client.ID)
	if err != nil {
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(w, err)
		return
	}

	switch outcome.Kind {
	case oauthserver.RefreshInvalid:
		tx.Rollback(r.Context()) //nolint:errcheck
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidGrant,
				"Invalid, expired, or revoked refresh token.",
			),
		)
	case oauthserver.RefreshReused:
		// The chain revocation already happened inside ConsumeRefreshToken — commit so it
		// sticks, then report the failure.
		if err := tx.Commit(r.Context()); err != nil {
			web.Error(w, err)
			return
		}
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidGrant,
				"Refresh token reuse detected; this client's token chain has been revoked. The user must re-authorize.",
			),
		)
	default: // RefreshRotated
		requestedScope := r.FormValue("scope")
		if requestedScope == "" {
			requestedScope = outcome.Record.Scope
		}
		if !oauthserver.ScopeIsSubset(requestedScope, outcome.Record.Scope) {
			tx.Rollback(r.Context()) //nolint:errcheck
			web.Error(
				w,
				action.NewError(
					http.StatusBadRequest,
					errcode.OAuthInvalidScope,
					"Requested scope exceeds the originally granted scope.",
				),
			)
			return
		}
		accessToken, err := state.MintOAuthToken(
			tenantctx.Or(r.Context(), outcome.Record.TenantID),
			outcome.Record.UserID,
			oauthAccessTokenTTLSeconds,
			requestedScope,
			client.Client.ClientID,
		)
		if err != nil {
			tx.Rollback(r.Context()) //nolint:errcheck
			web.Error(w, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			web.Error(w, err)
			return
		}
		web.WriteJSON(w, http.StatusOK, oauthTokenResponse{
			AccessToken:  accessToken,
			TokenType:    "Bearer",
			ExpiresIn:    oauthAccessTokenTTLSeconds,
			RefreshToken: &outcome.RawToken,
			Scope:        requestedScope,
		})
	}
}

func revokeEndpoint(w http.ResponseWriter, r *http.Request, state *web.State) {
	if err := r.ParseForm(); err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusBadRequest,
				errcode.OAuthInvalidRequest,
				"Invalid request body.",
			),
		)
		return
	}
	clientIDStr, clientSecret, ok := extractClientAuth(r)
	if !ok {
		web.Error(
			w,
			action.NewError(
				http.StatusUnauthorized,
				errcode.OAuthInvalidClient,
				"Client authentication is required.",
			),
		)
		return
	}
	client, ok := authenticateOAuthClient(w, r, state, clientIDStr, clientSecret)
	if !ok {
		return
	}
	token := r.FormValue("token")
	// Errors here still degrade to success per RFC 7009 §2.2 — this only turns a genuine
	// infrastructure failure into a 500 the caller can retry, not "token not found" into one.
	if err := oauthserver.RevokeRefreshToken(
		r.Context(),
		state.Pool,
		token,
		client.Client.ID,
	); err != nil {
		web.Error(w, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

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
	web.WriteJSON(w, http.StatusOK, doc)
}

// ------------------------------------------------------------------------------------------- Admin
// client management

type createOAuthClientBody struct {
	Name           string   `json:"name"`
	RedirectURIs   []string `json:"redirectUris"`
	AllowedScopes  []string `json:"allowedScopes,omitempty"`
	IsConfidential *bool    `json:"isConfidential,omitempty"`
}

func oauthClientToJSON(client *oauthserver.OAuthClient) map[string]any {
	var serviceUserID any
	if client.ServiceUserID != nil {
		serviceUserID = *client.ServiceUserID
	}
	return map[string]any{
		"id": client.ID, "clientId": client.ClientID, "name": client.Name,
		"redirectUris": client.RedirectURIs, "allowedScopes": client.AllowedScopes,
		"isConfidential": client.IsConfidential, "serviceUserId": serviceUserID,
	}
}

// createOAuthClientAdmin returns the raw clientSecret — the only response that ever will, same
// write-once discipline oauthserver.CreateClient's doc comment describes. Losing it means
// revoking this client and registering a new one, not "look it up again". Also provisions this
// client's client_credentials service user before creating the client row, so the two can't
// disagree — the synthetic external_subject/email are pure uniqueness keys, never shown to
// anyone or used to authenticate.
func createOAuthClientAdmin(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	var body createOAuthClientBody
	if !web.DecodeJSONBody(w, r, &body) {
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	isConfidential := body.IsConfidential == nil || *body.IsConfidential

	externalSubject := "oauth-client-" + uuid.New().String()
	serviceUser, err := sso.JitProvisionExternalUser(
		r.Context(),
		state.Pool,
		tenantID,
		"oauth2_client_credentials",
		externalSubject+"@service.internal",
		externalSubject,
	)
	if err != nil {
		web.Error(w, err)
		return
	}

	client, secret, err := oauthserver.CreateClient(
		r.Context(),
		state.Pool,
		oauthserver.CreateClientInput{
			TenantID:       tenantID,
			Name:           body.Name,
			RedirectURIs:   body.RedirectURIs,
			AllowedScopes:  body.AllowedScopes,
			IsConfidential: isConfidential,
			ServiceUserID:  serviceUser.ID,
		},
	)
	if err != nil {
		web.Error(w, err)
		return
	}
	dto := oauthClientToJSON(client)
	dto["clientSecret"] = secret
	web.WriteJSON(w, http.StatusCreated, map[string]any{"data": dto})
}

func listOAuthClientsAdmin(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	clients, err := oauthserver.ListClients(r.Context(), state.Pool, tenantID)
	if err != nil {
		web.Error(w, err)
		return
	}
	data := make([]map[string]any, len(clients))
	for i, c := range clients {
		data[i] = oauthClientToJSON(c)
	}
	web.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
}

func revokeOAuthClientAdmin(w http.ResponseWriter, r *http.Request, state *web.State) {
	rc := web.RC(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		web.Error(
			w,
			action.NewError(
				http.StatusNotFound,
				errcode.NotFound,
				"No such client in your tenant.",
			),
		)
		return
	}
	tenantID, err := state.Permissions.ScopedTenant(rc)
	if err != nil {
		web.Error(w, err)
		return
	}
	revoked, err := oauthserver.RevokeClient(r.Context(), state.Pool, tenantID, id)
	if err != nil {
		web.Error(w, err)
		return
	}
	if !revoked {
		web.Error(
			w,
			action.NewError(
				http.StatusNotFound,
				errcode.NotFound,
				"No such client in your tenant.",
			),
		)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func Mount(r *router.Router, state *web.State) {
	acc := web.AccessGroups(r, state)
	wrap := func(h func(http.ResponseWriter, *http.Request, *web.State)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h(w, r, state) }
	}
	acc.Authenticated.Get("/oauth/authorize", wrap(authorizeOAuth2))
	acc.Authenticated.Post("/oauth/authorize/decision", wrap(authorizeDecision))
	acc.SelfAuth.Post("/oauth/token", wrap(tokenEndpoint))
	acc.SelfAuth.Post("/oauth/revoke", wrap(revokeEndpoint))
	acc.Public.Get("/.well-known/oauth-authorization-server", wrap(discoveryMetadata))
	acc.Admin.Post("/admin/oauth/clients", wrap(createOAuthClientAdmin))
	acc.Admin.Get("/admin/oauth/clients", wrap(listOAuthClientsAdmin))
	acc.Admin.Delete("/admin/oauth/clients/{id}", wrap(revokeOAuthClientAdmin))
}
