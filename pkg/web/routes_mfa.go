package web

import (
	"encoding/json"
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
