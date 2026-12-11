// The authorization endpoint: the consent page, the person's decision and the code it hands out.

package oauth2routes

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"

	"github.com/metap-org/metap/pkg/action"

	"github.com/metap-org/metap/pkg/web"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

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
	in oauthserver.CreateCodeInput,
	clientState *string,
) (string, error) {
	_, rawCode, err := oauthserver.CreateAuthorizationCode(
		ctx,
		state.Pool,
		in,
	)
	if err != nil {
		return "", err
	}
	redirectTo := in.RedirectURI + withQuerySep(in.RedirectURI) + "code=" + percentEncode(rawCode)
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
		refuse(
			w,
			http.StatusBadRequest,
			errcode.OAuthUnsupportedResponseType,
			"Only response_type=code is supported.",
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
		refuse(
			w,
			http.StatusUnauthorized,
			errcode.Unauthorized,
			"A user session is required to authorize a client.",
		)
		return
	}
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	scope := q.Get("scope")
	clientState := nilIfEmpty(q.Get("state"))
	codeChallenge := nilIfEmpty(q.Get("code_challenge"))
	codeChallengeMethod := nilIfEmpty(q.Get("code_challenge_method"))

	client, err := usableClient(r.Context(), state, clientID, tenantID)
	if err != nil {
		web.Error(w, err)
		return
	}
	// Rebind redirectURI to the trusted, pre-registered copy rather than the raw query value it
	// happens to equal — every later use (including the eventual http.Redirect) then flows from
	// this client's own config, not from request input, which is what actually breaks the taint
	// path a static analyzer follows (equality against an allowlist entry doesn't, on its own,
	// make the analyzer stop treating the original query value as tainted).
	registered := slices.Index(client.RedirectURIs, redirectURI)
	if registered < 0 {
		refuse(
			w,
			http.StatusBadRequest,
			errcode.OAuthInvalidRequest,
			"redirect_uri is not registered for this client.",
		)
		return
	}
	redirectURI = client.RedirectURIs[registered]
	if codeChallengeMethod != nil && *codeChallengeMethod != "S256" {
		refuse(
			w,
			http.StatusBadRequest,
			errcode.OAuthInvalidRequest,
			"Only code_challenge_method=S256 is supported.",
		)
		return
	}
	if !client.IsConfidential && codeChallenge == nil {
		refuse(
			w,
			http.StatusBadRequest,
			errcode.OAuthInvalidRequest,
			"code_challenge (PKCE) is required for a public client.",
		)
		return
	}
	if !oauthserver.ScopeIsSubset(scope, strings.Join(client.AllowedScopes, " ")) {
		refuse(
			w,
			http.StatusBadRequest,
			errcode.OAuthInvalidScope,
			"Requested scope exceeds what this client is allowed to request.",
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
		redirectTo, err := issueAuthorizationCode(r.Context(), state, oauthserver.CreateCodeInput{
			ClientID:            client.ID,
			TenantID:            tenantID,
			UserID:              userID,
			RedirectURI:         redirectURI,
			Scope:               scope,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: codeChallengeMethod,
		}, clientState)
		if err != nil {
			web.Error(w, err)
			return
		}
		// False positive below: redirectURI (what issueAuthorizationCode builds redirectTo
		// from) was already checked a few lines above against client.RedirectURIs — an
		// exact-match allowlist of this OAuth2 client's own pre-registered redirect URIs, not
		// an unconstrained echo of request input. Standard RFC 6749 authorization_code redirect
		// validation, the same allowlist pattern the rule's own message recommends.
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect codeql[go/unvalidated-url-redirection]
		http.Redirect(w, r, redirectTo, http.StatusFound)
		return
	}

	askConsent(w, r, state, client.Name, oauthserver.CreatePendingAuthorizationInput{
		ClientID:            client.ID,
		TenantID:            tenantID,
		UserID:              userID,
		RedirectURI:         redirectURI,
		Scope:               scope,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: codeChallengeMethod,
		ClientState:         clientState,
	})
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
		httpx.WriteJSON(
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
	redirectTo, err := issueAuthorizationCode(r.Context(), state, oauthserver.CreateCodeInput{
		ClientID:            pending.ClientID,
		TenantID:            tenantID,
		UserID:              userID,
		RedirectURI:         pending.RedirectURI,
		Scope:               pending.Scope,
		CodeChallenge:       pending.CodeChallenge,
		CodeChallengeMethod: pending.CodeChallengeMethod,
	}, pending.ClientState)
	if err != nil {
		web.Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"redirectTo": redirectTo})
}

func refuse(w http.ResponseWriter, status uint16, code, message string) {
	web.Error(w, action.NewError(status, code, message))
}

// usableClient is the registered, unrevoked client of the caller's tenant.
func usableClient(
	ctx context.Context,
	state *web.State,
	clientID string,
	tenantID uuid.UUID,
) (*oauthserver.OAuthClient, error) {
	found, err := oauthserver.GetClientByClientID(ctx, state.Pool, clientID)
	if err != nil {
		return nil, err
	}
	invalid := func(status uint16, message string) error {
		return action.NewError(status, errcode.OAuthInvalidClient, message)
	}
	if found == nil {
		return nil, invalid(http.StatusBadRequest, "Unknown client_id.")
	}
	client := found.Client
	if client.RevokedAt != nil {
		return nil, invalid(http.StatusBadRequest, "This client has been revoked.")
	}
	if client.TenantID != uuid.Nil && client.TenantID != tenantID {
		return nil, invalid(http.StatusForbidden, "This client does not belong to your tenant.")
	}
	return &client, nil
}

// askConsent parks the authorization and shows the consent page for it.
func askConsent(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	clientName string,
	in oauthserver.CreatePendingAuthorizationInput,
) {
	pending, err := oauthserver.CreatePendingAuthorization(r.Context(), state.Pool, in)
	if err != nil {
		web.Error(w, err)
		return
	}
	w.Header().Set(standard.HeaderContentType, "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(consentPageHTML(clientName, in.Scope, pending.ID)))
}
