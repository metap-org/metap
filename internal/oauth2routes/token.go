// The token and revocation endpoints, one function per grant.

package oauth2routes

import (
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"

	"github.com/metap-org/metap/pkg/web"

	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
)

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
	IDToken      string  `json:"id_token,omitempty"`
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
	httpx.WriteJSON(w, http.StatusOK, oauthTokenResponse{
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

	if state.OwnClient != nil && client.Client.ClientID == state.OwnClient.ID {
		ownTokens(w, r, state, record)
		return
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

	httpx.WriteJSON(w, http.StatusOK, oauthTokenResponse{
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
		httpx.WriteJSON(w, http.StatusOK, oauthTokenResponse{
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
