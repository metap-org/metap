// Package errcode holds the stable machine-readable error codes metap returns (the "code" in the
// REST error body and ServiceError.Code). A client switches on these, so each is declared once here and never retyped as a
// string literal. Standard library only, like the rest of pkg/kit, so non-metap services can use it.
package errcode

const (
	ValidationFailed = "validation_failed" // 400: input failed validation, field errors say which
	Unauthorized     = "unauthorized"      // 401: no or invalid credentials
	Forbidden        = "forbidden"         // 403: authenticated but not permitted
	NotFound         = "not_found"         // 404: a route or non-record resource does not exist
	RecordNotFound   = "record_not_found"  // 404: the record does not exist (or is not visible)
	VersionConflict  = "version_conflict"  // 409: optimistic lock, expectedVersion is stale
	UniqueViolation  = "unique_violation"  // 409: a unique field or constraint collided
	RecordReferenced = "record_referenced" // 409: delete blocked, other records still reference it
	PayloadTooLarge  = "payload_too_large" // 413: request body over the limit
	TooBusy          = "too_busy"          // 503: the process has as many requests as it takes at once, retry soon
	InternalError    = "internal_error"    // 500: unexpected failure, details are in the server log

	EntityNotFound    = "entity_not_found"   // 404: no such entity in the metadata registry
	TenantUnavailable = "tenant_unavailable" // 403/503: the tenant is suspended, expired, migrating or being provisioned
	TenantElsewhere   = "tenant_elsewhere"   // 421: other processes serve the tenant
	TenantNotFound    = "tenant_not_found"   // 404: the tenant was deleted
	UnknownListView   = "unknown_list_view"  // 400: the list view asked for is not declared on the entity
	NoWorkflow        = "no_workflow"        // 400: the entity declares no workflow
	CronJobNotFound   = "cron_job_not_found" // 404: no such cron job
	ActionNotFound    = "action_not_found"   // 404: the entity declares no such action
	NotTokenIssuer    = "not_token_issuer"   // 501: this service only verifies tokens, login goes to the issuer

	InvalidTransition          = "invalid_transition"   // 409/400: the workflow does not allow this action from the current state
	InvalidRequestBody         = "invalid_request_body" // 400: the body is not the JSON this route takes
	InvalidType                = "invalid_type"
	InvalidMultipart           = "invalid_multipart"
	InvalidAggregate           = "invalid_aggregate"
	InvalidCursor              = "invalid_cursor"
	InvalidOffset              = "invalid_offset"
	SearchNotSupported         = "search_not_supported"
	InvalidCredentials         = "invalid_credentials"
	InvalidJQL                 = "invalid_jql"
	InvalidConfigValue         = "invalid_config_value"
	UnsupportedPolicyCondition = "unsupported_policy_condition"
	UnsupportedQuery           = "unsupported_query" // 400: the entity's store cannot do what the query asks (search, offset, total, ...)
	ReadOnly                   = "read_only"         // 405: the entity's store is read-only, so this write is refused

	// Sign-in and user administration (roadmap 113).
	CaptchaFailed         = "captcha_failed"           // 400: the proof-of-humanity token was missing or wrong
	DomainNotVerified     = "domain_not_verified"      // 409: the DNS record that proves a domain is owned was not found yet
	SignupDisabled        = "signup_disabled"          // 403: self-service signup is switched off
	SignupInvalid         = "signup_invalid"           // 400: unknown, expired or used signup link
	MFAInvalidCode        = "mfa_invalid_code"         // 401: wrong, replayed or used-up second-factor code
	MFAChallenge          = "mfa_challenge"            // 401: the second-step token expired or ran out of tries
	MFAAlreadyOn          = "mfa_already_on"           // 409
	MFANotEnrolled        = "mfa_not_enrolled"         // 409
	WebAuthnInvalid       = "webauthn_invalid"         // 400: the authenticator's answer did not verify, or no setup was begun
	WebAuthnLimit         = "webauthn_limit"           // 409: the account has the most security keys it may
	WebAuthnKeyNotAllowed = "webauthn_key_not_allowed" // 403: this tenant does not accept that kind of key
	PasskeyDisabled       = "passkey_disabled"         // 403: this tenant does not let people sign in with a passkey
	WebAuthnDisabled      = "webauthn_disabled"        // 501: this deployment has no WebAuthn relying party configured
	AccountLocked         = "account_locked"           // 429: too many failed sign-ins, retry later
	AccountDisabled       = "account_disabled"         // 403: the identity or this membership is disabled
	// AuthContextUnavailable (503): the caller's session, roles or AUTH_CONTEXT_ENTITY attributes could
	// not be read, so the request cannot be judged. AuthContextAmbiguous (403): more than one record of that entity names
	// the caller.
	AuthContextUnavailable = "auth_context_unavailable"
	AuthContextAmbiguous   = "auth_context_ambiguous"
	SessionRevoked         = "session_revoked"      // 401: token issued before the user's sessions were revoked
	NoTenantAccess         = "no_tenant_access"     // 403: signed in, but not an active member of that tenant
	AlreadyMember          = "already_member"       // 409: the person is already a member of the tenant
	MemberNotAddable       = "member_not_addable"   // 409: an admin of a scope may not add this person, a workspace admin decides
	WeakPassword           = "weak_password"        // 400: password fails the policy
	LastAdmin              = "last_admin"           // 409: the change would leave the tenant without an admin
	SelfModification       = "self_modification"    // 409: an admin cannot disable, remove or demote themselves
	OwnerProtected         = "owner_protected"      // 403: only the tenant owner may change the owner
	SSORequired            = "sso_required"         // 403: this tenant signs in through its identity provider, not a password
	UseAccounts            = "use_accounts"         // 403: people sign in at the accounts service, not here
	EmailNotProven         = "email_not_proven"     // 403: the provider does not run the mailbox of the address
	SecondFactorNeeded     = "second_factor_needed" // 403: the workspace needs an account with a second factor
	SignInAgain            = "sign_in_again"        // 403: the person has to sign in at the accounts service once more first
	SSOFailed              = "sso_failed"           // 400/403: the single sign-in could not be completed
	SSOConnectionLimit     = "sso_connection_limit" // 409: the database has the most single sign-on connections it may
	SSODomainTaken         = "sso_domain_taken"     // 409: another connection of this workspace owns the domain
	WrongPassword          = "wrong_password"       // 400: the current password given to a change is wrong

	// Invitations and password reset (roadmap 113 P2).
	InviteLimit           = "invite_limit"             // 429: an admin of a scope sent, or the address got, too many invitations in 24 hours
	InvitationInvalid     = "invitation_invalid"       // 400: unknown, expired, used or revoked invitation link
	InvitationNeedsSignIn = "invitation_needs_sign_in" // 409: the account signs in through an identity provider
	ResetTokenInvalid     = "reset_token_invalid"      // 400: unknown, expired or used reset link

	// Tenant administration (roadmap 113 P3).
	TenantInvalidState = "tenant_invalid_state" // 409: the tenant's state does not allow this (suspend a deleted tenant, delete twice, ...)
	NotSupported       = "not_supported"        // 501: this deployment does not offer the operation (no tenancy service to manage workspaces)

	// Role catalog (roadmap 114).
	RoleInUse  = "role_in_use" // 409: delete blocked, members hold the role or policies name it
	RoleExists = "role_exists" // 409: the tenant already has a role of that name
)

// OAuth 2.0 error codes (RFC 6749 section 5.2 and 4.1.2.1): a third-party client library switches
// on these exact strings, so they are protocol values, not ours to rename.
const (
	OAuthInvalidRequest          = "invalid_request"
	OAuthInvalidClient           = "invalid_client"
	OAuthInvalidGrant            = "invalid_grant"
	OAuthInvalidScope            = "invalid_scope"
	OAuthUnauthorizedClient      = "unauthorized_client"
	OAuthUnsupportedGrantType    = "unsupported_grant_type"
	OAuthUnsupportedResponseType = "unsupported_response_type"
)
