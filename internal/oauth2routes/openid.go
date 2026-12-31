// OpenID Connect for the other services of the same deployment (web.OwnClient): one of them asks here who somebody is.

package oauth2routes

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/jwks"
	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/web"
)

const (
	scopeOpenID       = "openid"
	idTokenTTL        = 5 * time.Minute
	ownClientCallback = "/auth/with/accounts/callback"
	// signedInScope carries in a code when the person signed in, for auth_time. Nobody can ask for it.
	signedInScope = "signed_in:"
	// justNow is how old a session may be when the asking service wants the person to sign in again.
	justNow = 5 * time.Minute
)

// authorize sends a request of the own client its way and all others to the ordinary endpoint, which needs a session.
func authorize(w http.ResponseWriter, r *http.Request, state *web.State) {
	if r.URL.Query().Get("client_id") == state.OwnClient.ID {
		authorizeOwn(w, r, state)
		return
	}
	if _, ok := web.RequireAuth(w, r, state); ok {
		authorizeOAuth2(w, r, state)
	}
}

// authorizeOwn answers a workspace's request with a code. It asks for no consent, as the asking service is the same
// product, and it sends a browser without a session to the sign-in page and has it come back.
func authorizeOwn(w http.ResponseWriter, r *http.Request, state *web.State) {
	q := r.URL.Query()
	bad := func(message string) { refuse(w, http.StatusBadRequest, errcode.OAuthInvalidRequest, message) }
	returnTo, err := ownReturn(r, state, q.Get("redirect_uri"))
	if err != nil {
		web.Error(w, err)
		return
	}
	switch {
	case returnTo == "":
		bad("redirect_uri is no address of a workspace.")
		return
	case q.Get("response_type") != "code":
		bad("Only response_type=code is supported.")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" ||
		q.Get("state") == "" || q.Get("nonce") == "":
		bad("state, nonce and code_challenge with S256 are required.")
		return
	case !oauthserver.ScopeIsSubset(scopeOpenID, q.Get("scope")):
		bad("The scope openid is required.")
		return
	}
	rc, signedIn := web.SessionOf(r, state)
	if !signedIn {
		w.Header().Set("Location", "/login?next="+url.QueryEscape(r.URL.RequestURI()))
		w.WriteHeader(http.StatusFound)
		return
	}
	_, signedInAt, err := identity.SessionOpened(r.Context(), state.Pool, rc.SessionID)
	if err != nil {
		web.Error(w, err)
		return
	}
	if q.Get("prompt") == "login" && time.Since(signedInAt) > justNow {
		w.Header().Set("Location", "/login?again=1&next="+url.QueryEscape(r.URL.RequestURI()))
		w.WriteHeader(http.StatusFound)
		return
	}
	person, err := uuid.Parse(rc.UserID)
	if err != nil {
		web.Error(w, err)
		return
	}
	tenant := tenantctx.From(r.Context())
	client, err := usableClient(r.Context(), state, state.OwnClient.ID, tenant)
	if err != nil {
		web.Error(w, err)
		return
	}
	target, err := issueAuthorizationCode(r.Context(), state, oauthserver.CreateCodeInput{
		ClientID:    client.ID,
		TenantID:    tenant,
		UserID:      person,
		RedirectURI: returnTo,
		Scope: scopeOpenID + " " + signedInScope + strconv.FormatInt(
			signedInAt.Unix(),
			10,
		),
		CodeChallenge:       nilIfEmpty(q.Get("code_challenge")),
		CodeChallengeMethod: nilIfEmpty("S256"),
		Nonce:               q.Get("nonce"),
	}, nilIfEmpty(q.Get("state")))
	if err != nil {
		web.Error(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// ownReturn is the callback at the address asked for, when that is a workspace's, else "". Scheme and port are those of
// this service's own public address, so a code never goes out over plain http or to another port.
func ownReturn(r *http.Request, state *web.State, asked string) (string, error) {
	u, err := url.Parse(asked)
	if err != nil {
		return "", nil
	}
	host, ok := tenancy.NormalizeHostname(u.Host)
	if !ok {
		return "", nil
	}
	returnTo := tenantctx.OriginAt(state.PublicAppURL, host) + ownClientCallback
	if returnTo != asked {
		return "", nil
	}
	ours, err := state.OwnClient.IsWorkspace(r.Context(), host)
	if err != nil || !ours {
		return "", err
	}
	return returnTo, nil
}

func signedIn(scope string) time.Time {
	for _, s := range oauthserver.ScopeTokens(scope) {
		if at, ok := strings.CutPrefix(s, signedInScope); ok {
			if seconds, err := strconv.ParseInt(at, 10, 64); err == nil {
				return time.Unix(seconds, 0)
			}
		}
	}
	return time.Time{}
}

// ownTokens answers the exchange of a code of the own client with an id_token. The access token opens nothing: it is
// there because the protocol has one.
func ownTokens(
	w http.ResponseWriter,
	r *http.Request,
	state *web.State,
	code *oauthserver.AuthorizationCode,
) {
	ctx := r.Context()
	member, err := identity.GetMember(ctx, state.Pool, tenantctx.From(ctx), code.UserID)
	if err != nil || member.Status != identity.StatusActive {
		refuse(w, http.StatusBadRequest, errcode.OAuthInvalidGrant, "This account is not active.")
		return
	}
	factors, err := identity.SecondFactorsOf(ctx, state.Pool, member.AccountID)
	if err != nil {
		web.Error(w, err)
		return
	}
	id := jwks.IDToken{
		Issuer:   strings.TrimRight(state.PublicAppURL, "/"),
		ClientID: state.OwnClient.ID,
		Subject:  member.ID.String(),
		Nonce:    code.Nonce,
		Email:    member.Email,
		Name:     member.DisplayName,
		// Nobody with a second factor gets a session here without it.
		SecondFactor: factors.TOTP || factors.WebAuthn > 0,
		SignedIn:     signedIn(code.Scope),
	}
	token, err := state.TokenSigner.MintIDToken(id, idTokenTTL)
	if err != nil {
		web.Error(w, err)
		return
	}
	nothing, err := oauthserver.GenerateOpaqueToken()
	if err != nil {
		web.Error(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, oauthTokenResponse{
		AccessToken: nothing,
		TokenType:   "Bearer",
		ExpiresIn:   uint64(idTokenTTL.Seconds()),
		Scope:       scopeOpenID,
		IDToken:     token,
	})
}

// openIDMetadata is OpenID Connect Discovery 1.0. Its addresses are absolute, unlike those of discoveryMetadata.
func openIDMetadata(w http.ResponseWriter, _ *http.Request, state *web.State) {
	issuer := strings.TrimRight(state.PublicAppURL, "/")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                issuer + "/oauth/authorize",
		"token_endpoint":                        issuer + "/oauth/token",
		"jwks_uri":                              issuer + "/.well-known/jwks.json",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"EdDSA"},
		"scopes_supported":                      []string{scopeOpenID, "email", "profile"},
		"code_challenge_methods_supported":      []string{"S256"},
		"claims_supported": []string{
			"sub", "email", "email_verified", "name", "nonce", "amr", "auth_time",
		},
	})
}
