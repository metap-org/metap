package web

import (
	"encoding/json"
	"github.com/google/uuid"
	"net/http"

	"github.com/metap-org/metap/pkg/kit/httpx"
)

type mfaCodeBody struct {
	MFAToken string `json:"mfaToken"`
	Code     string `json:"code"`
}

// loginMFA is the second step of a sign-in: the challenge token plus a TOTP or recovery code.
func loginMFA(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body mfaCodeBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := state.Signin().LoginMFA(r.Context(), body.MFAToken, body.Code, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeGrant(w, state, g)
}

type webauthnLoginBody struct {
	MFAToken   string          `json:"mfaToken"`
	Credential json.RawMessage `json:"credential"`
}

// loginWebAuthnOptions starts answering a sign-in challenge with a security key.
func loginWebAuthnOptions(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body webauthnLoginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	options, err := state.Signin().LoginWebAuthnOptions(r.Context(), body.MFAToken)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(
		w,
		http.StatusOK,
		map[string]any{"data": map[string]any{"options": json.RawMessage(options)}},
	)
}

// loginWebAuthn is the second step of a sign-in answered with a security key.
func loginWebAuthn(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body webauthnLoginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := state.Signin().
		LoginWebAuthn(r.Context(), body.MFAToken, body.Credential, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeGrant(w, state, g)
}

// webauthnSetupOptions starts registering a key for a person the tenant forces to have a second factor.
func webauthnSetupOptions(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body webauthnLoginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	options, err := state.Signin().WebAuthnSetupStart(r.Context(), body.MFAToken)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(
		w,
		http.StatusOK,
		map[string]any{"data": map[string]any{"options": json.RawMessage(options)}},
	)
}

// webauthnSetupConfirm finishes that registration and the sign-in that was waiting on it.
func webauthnSetupConfirm(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body webauthnLoginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := state.Signin().
		WebAuthnSetupConfirm(r.Context(), body.MFAToken, body.Credential, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeGrant(w, state, g)
}

// mfaSetup starts enrolment for a person the tenant forces to have a second factor.
func mfaSetup(w http.ResponseWriter, r *http.Request, state *State) {
	var body mfaCodeBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	secret, uri, err := state.Signin().MFASetupStart(r.Context(), body.MFAToken)
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(
		w,
		http.StatusOK,
		map[string]any{"data": map[string]any{"secret": secret, "otpauthUri": uri}},
	)
}

// mfaSetupConfirm checks the first code, turns the factor on, shows the recovery codes once and
// finishes the sign-in that was waiting on it.
func mfaSetupConfirm(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body mfaCodeBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	g, err := state.Signin().
		MFASetupConfirm(r.Context(), body.MFAToken, body.Code, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeGrant(w, state, g)
}

type passkeyLoginBody struct {
	CeremonyID uuid.UUID       `json:"ceremonyId"`
	Credential json.RawMessage `json:"credential"`
	TenantID   *uuid.UUID      `json:"tenantId"`
}

// passkeyOptions starts a passkey sign-in: no body, no email, no session.
func passkeyOptions(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	id, options, err := state.Signin().PasskeyOptions(r.Context())
	if err != nil {
		Error(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"ceremonyId": id,
		"options":    json.RawMessage(options),
	}})
}

// passkeyLogin finishes it: a session, or the tenants to choose from (with a token to post back).
func passkeyLogin(w http.ResponseWriter, r *http.Request, state *State) {
	if !requireIssuer(w, state) {
		return
	}
	var body passkeyLoginBody
	if !DecodeJSONBody(w, r, &body) {
		return
	}
	// A front proxy that resolved the tenant from the host passes it as X-Tenant-ID; the body wins.
	if body.TenantID == nil {
		if id, err := uuid.Parse(r.Header.Get("X-Tenant-ID")); err == nil {
			body.TenantID = &id
		}
	}
	out, err := state.Signin().
		PasskeyLogin(r.Context(), body.CeremonyID, body.Credential, body.TenantID, clientOf(r, state))
	if err != nil {
		Error(w, err)
		return
	}
	writeOutcome(w, state, out)
}
