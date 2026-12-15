// Public account self-service (roadmap 113 P2): accepting an invitation and resetting a forgotten
// password. REST, like login, because accepting signs the person in (sets the session cookie) and
// none of it has a session to authenticate a typed call with. Tokens travel in POST bodies, never
// in a URL this server logs. The flows themselves are pkg/signin's.
package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

type tokenBody struct {
	Token string `json:"token"`
}

// lookupInvitation tells the accept page what to ask for: a new password (a brand-new account) or
// the current one (an existing account), and the policy it must meet.
func (h signinRoutes) lookupInvitation(w http.ResponseWriter, r *http.Request) {
	var body tokenBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	v, err := h.signin.LookupInvitation(r.Context(), body.Token)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"email":       v.Email,
		"displayName": v.DisplayName,
		"tenantId":    v.TenantID,
		"tenantName": nullableString(
			v.TenantName,
		),
		"expiresAt": v.ExpiresAt.UTC().Format(time.RFC3339),
		// "set": choose a password; "confirm": type the current one; "provider": sign in elsewhere.
		"passwordMode":      v.PasswordMode,
		"minPasswordLength": v.MinPasswordLength,
	}})
}

type acceptInvitationBody struct {
	Token       string `json:"token"`
	Password    string `json:"password"`
	DisplayName string `json:"displayName"`
}

// acceptInvitation joins the tenant and signs the person in (signin.Service.AcceptInvitation).
func (h signinRoutes) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	var body acceptInvitationBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := h.signin.
		AcceptInvitation(r.Context(), body.Token, body.Password, body.DisplayName, h.clientOf(r))
	if err != nil {
		Error(w, err)
		return
	}
	h.writeGrant(w, g)
}

type forgotPasswordBody struct {
	Email string `json:"email"`
}

// forgotPassword always answers 202 the same way and sends the email in the background, so neither
// the answer nor its timing tells whether an account exists.
func (h signinRoutes) forgotPassword(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	var body forgotPasswordBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	ctx, email := context.WithoutCancel(r.Context()), strings.TrimSpace(body.Email)
	goBackground("password-reset-email", func() { h.signin.RequestPasswordReset(ctx, email) })
	httpx.WriteJSON(
		w,
		http.StatusAccepted,
		map[string]any{"data": map[string]any{"accepted": true}},
	)
}

type resetPasswordBody struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// resetPassword sets the new password from a reset link. It signs nobody in (every session of the
// account is revoked): the person signs in with the new password next.
func (h signinRoutes) resetPassword(w http.ResponseWriter, r *http.Request) {
	if !h.requireIssuer(w) {
		return
	}
	var body resetPasswordBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	if err := h.signin.ResetPassword(r.Context(), body.Token, body.Password); err != nil {
		Error(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type cancelDeletionBody struct {
	Token string `json:"token"`
}

// cancelWorkspaceDeletion is POST /auth/workspace-deletion/cancel: the emailed link's token reopens
// a workspace whose owner asked to delete it (UC-81). Public, like the other link-token routes,
// because the workspace is suspended and nobody can sign in to it meanwhile.
func (h signinRoutes) cancelWorkspaceDeletion(w http.ResponseWriter, r *http.Request) {
	var body cancelDeletionBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	if err := h.signin.CancelWorkspaceDeletion(r.Context(), body.Token); err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"cancelled": true}})
}
