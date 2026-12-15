package mfa

import (
	"encoding/json"
	"time"
)

// The names are what the OpenAPI document shows, so they stay as they were when these lived in
// package admin.

type MfaStatus struct {
	Enabled bool `json:"enabled" required:"false"`
	// TOTP is whether an authenticator app is set up; Enabled is also true with only security keys.
	TOTP              bool          `json:"totp"              required:"false"`
	RecoveryCodesLeft int32         `json:"recoveryCodesLeft" required:"false"`
	Webauthn          []WebauthnKey `json:"webauthn"          required:"false"`
}

type MfaEnrollment struct {
	Secret     string `json:"secret"     required:"false"`
	OtpauthUri string `json:"otpauthUri" required:"false"`
}

type MfaCodeRequest struct {
	Code string `json:"code" required:"false"`
}

type MfaRecoveryCodes struct {
	Codes []string `json:"codes" required:"false"`
}

// WebauthnKey is one registered security key or passkey. The public key never leaves the server.
type WebauthnKey struct {
	ID             string     `json:"id"             required:"false"`
	Name           string     `json:"name"           required:"false"`
	CreatedAt      time.Time  `json:"createdAt"      required:"false"`
	LastUsedAt     *time.Time `json:"lastUsedAt"     required:"false"`
	Transports     []string   `json:"transports"     required:"false"`
	BackupEligible bool       `json:"backupEligible" required:"false"`
	// Passkey: it may sign the person in without a password (registered as a passkey, with the person
	// verified). Other keys are a second factor only.
	Passkey bool `json:"passkey" required:"false"`
}

// WebauthnRegistrationBegin is the optional body that starts registering a key. Passkey asks for a
// discoverable key with user verification, which can sign the person in without a password.
type WebauthnRegistrationBegin struct {
	Passkey bool `json:"passkey" required:"false"`
}

// WebauthnRegistrationOptions is what navigator.credentials.create() takes (its `publicKey`
// member, in the WebAuthn JSON form).
type WebauthnRegistrationOptions struct {
	Options json.RawMessage `json:"options" required:"false"`
}

// WebauthnRegistrationRequest finishes a registration. Password is the caller's current one; Code is
// a current or recovery code when the account already has a second factor.
type WebauthnRegistrationRequest struct {
	Name       string          `json:"name"       required:"false"`
	Password   string          `json:"password"   required:"false"`
	Code       string          `json:"code"       required:"false"`
	Credential json.RawMessage `json:"credential" required:"false"`
}

// WebauthnRegistered is the new key and, when it is the account's first second factor, the recovery
// codes (shown once).
type WebauthnRegistered struct {
	Key           WebauthnKey `json:"key"           required:"false"`
	RecoveryCodes []string    `json:"recoveryCodes" required:"false"`
}

type WebauthnRename struct {
	Name string `json:"name" required:"false"`
}

// WebauthnProof is what removing a key needs: the current password and, since the account has a
// second factor, a current or recovery code.
type WebauthnProof struct {
	Password string `json:"password" required:"false"`
	Code     string `json:"code"     required:"false"`
}

// WebauthnAssertion is the authenticator's answer to the options StepUpOptions returned.
type WebauthnAssertion struct {
	Credential json.RawMessage `json:"credential" required:"false"`
}

// WebauthnStepUp is a one-use proof that stands for a second-factor code in the next sensitive request.
type WebauthnStepUp struct {
	Token            string `json:"token"            required:"false"`
	ExpiresInSeconds int32  `json:"expiresInSeconds" required:"false"`
}
