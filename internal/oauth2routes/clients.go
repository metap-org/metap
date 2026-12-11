// Administration of registered OAuth2 clients.

package oauth2routes

import (
	"net/http"

	"github.com/metap-org/metap/pkg/action"

	"github.com/metap-org/metap/pkg/web"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/oauthserver"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/httpx"
)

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
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"data": dto})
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
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data})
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
