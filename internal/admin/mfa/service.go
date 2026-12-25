// Package mfa is a person's own two-factor sign-in (roadmap 115 M3) as an administrative slice:
// turning it on and off, the recovery codes, its status. The factor and its TOTP arithmetic live in
// pkg/auth/identity; this slice is who may ask, in what order, and what is audited. An admin
// resetting someone else's factor is a user-administration operation and stays with the users
// service (it needs the owner and shared-identity guards).
package mfa

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// AssertionVerifier turns the authenticator's assertion into the credential as it must now be stored,
// from the ceremony session kept at begin and the keys the person has.
type AssertionVerifier func(session []byte, keys []webauthn.Credential) (webauthn.Credential, error)

// Proof is how a caller shows it is the account owner before a key is added or removed.
type Proof struct {
	Password string
	// Code is a current or recovery code; checked when the account already has a second factor.
	Code string
}

// Verifier turns the authenticator's answer into the credential to store, from the ceremony session
// kept at begin and the keys the account already has.
type Verifier func(session []byte, existing []webauthn.Credential) (webauthn.Credential, error)

// MFARepository is where a person's second factor lives. It belongs to the person's identity (one factor for
// someone in several tenants), not to one membership. Every error is pkg/auth/identity's
// (ErrNotFound, ErrMFAAlreadyOn, ErrMFAEnrollNotRun, ErrMFANotEnrolled, ErrMFAInvalidCode,
// ErrMFALocked), which kernel.IdentityErr maps onto the platform envelope.
//
// Disable and Regenerate check a code and then act in ONE unit of work, and a wrong code must still
// be counted (it is what stops guessing): how that is done is the store's business, not the
// service's.
type MFARepository interface {
	// AccountOf is the person behind a membership; identity.ErrNotFound when there is none.
	AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error)
	// Email is the person's address, the account label an authenticator app shows.
	Email(ctx context.Context, id uuid.UUID) (string, error)
	// Status says whether a confirmed factor exists and how many recovery codes are unused (0 when off).
	Status(ctx context.Context, id uuid.UUID) (on bool, codesLeft int, err error)
	// HasTOTP says whether the person has a confirmed authenticator app (Status is true for a person who
	// has only security keys too).
	HasTOTP(ctx context.Context, id uuid.UUID) (bool, error)
	// Begin starts (or restarts) enrolment and returns the secret and the otpauth URI the app scans.
	Begin(
		ctx context.Context,
		id uuid.UUID,
		account string,
		now time.Time,
	) (secret, uri string, err error)
	// Confirm checks the first code from the app, turns the factor on and returns the recovery codes.
	Confirm(ctx context.Context, id uuid.UUID, code string, now time.Time) ([]string, error)
	// Disable checks a current or recovery code and turns the factor off.
	Disable(ctx context.Context, id uuid.UUID, code string, now time.Time) error
	// Regenerate checks a current or recovery code and replaces every recovery code.
	Regenerate(ctx context.Context, id uuid.UUID, code string, now time.Time) ([]string, error)

	// Keys lists the person's security keys and passkeys.
	Keys(ctx context.Context, id uuid.UUID) ([]identity.WebAuthnKey, error)
	// SaveRegistration keeps the state of a begun registration (as a passkey or not), replacing an earlier one.
	SaveRegistration(
		ctx context.Context,
		id uuid.UUID,
		passkey bool,
		session []byte,
		now time.Time,
	) error
	// AddKey checks proof, takes the begun registration, lets verify judge the answer and stores the
	// key, in ONE unit of work. A wrong password or code is counted. recovery holds the recovery codes
	// when this is the account's first second factor, nil otherwise.
	AddKey(
		ctx context.Context,
		id uuid.UUID,
		proof Proof,
		name string,
		verify Verifier,
		now time.Time,
	) (key identity.WebAuthnKey, recovery []string, err error)
	// SaveStepUp keeps the state of a begun assertion that confirms a sensitive action.
	SaveStepUp(ctx context.Context, id uuid.UUID, session []byte, now time.Time) error
	// FinishStepUp takes the begun assertion, lets verify judge the answer against the person's keys,
	// records the key's use and issues the one-use proof, in ONE unit of work.
	FinishStepUp(
		ctx context.Context,
		id uuid.UUID,
		verify AssertionVerifier,
		now time.Time,
	) (string, error)
	// RenameKey renames one of the person's keys (identity.ErrNotFound when it is not theirs).
	RenameKey(ctx context.Context, id, key uuid.UUID, name string) error
	// RemoveKey checks proof and deletes the key (and the recovery codes if no factor is left).
	RemoveKey(ctx context.Context, id, key uuid.UUID, proof Proof, now time.Time) error
}

// AuditEntityUsers is the audit entity a member's own account changes are recorded under.
const AuditEntityUsers = "meta_users"

type Service struct {
	repo  MFARepository
	audit kernel.Auditor
	// sink, when set, makes a change and its audit entry one transaction on the shared database; nil
	// keeps "change, then record best-effort".
	sink action.Sink
	now  func() time.Time
	// ceremony runs the WebAuthn registrations; nil means this deployment has none configured.
	ceremony webauthn.Ceremony
	// enabled says whether the tenant lets its members register keys (auth.webauthnEnabled); nil: yes.
	enabled func(ctx context.Context, tenant uuid.UUID) bool
	// keyPolicy says which keys the tenant accepts at registration; nil: any.
	keyPolicy func(ctx context.Context, tenant uuid.UUID) KeyPolicy
}

// KeyPolicy is what a tenant accepts of a key at registration.
type KeyPolicy struct {
	// AllowSynced is whether a key synced to a cloud account (backup eligible) is accepted.
	AllowSynced bool
	// AAGUIDs are the accepted authenticator models, as UUID strings; empty accepts any.
	AAGUIDs []string
}

// refuses is the 403 for a credential the policy does not accept, nil when it accepts it.
func (p KeyPolicy) refuses(c webauthn.Credential) error {
	if !p.AllowSynced && c.BackupEligible {
		return kernel.Err(
			http.StatusForbidden,
			errcode.WebAuthnKeyNotAllowed,
			"This workspace accepts only keys that stay on one device.",
		)
	}
	if len(p.AAGUIDs) == 0 {
		return nil
	}
	model, err := uuid.FromBytes(c.AAGUID)
	if err == nil && slices.Contains(p.AAGUIDs, model.String()) {
		return nil
	}
	return kernel.Err(
		http.StatusForbidden,
		errcode.WebAuthnKeyNotAllowed,
		"This workspace does not accept that kind of key.",
	)
}

// WithKeyPolicy lets a tenant restrict which keys may be registered and returns s; nil accepts any.
func (s *Service) WithKeyPolicy(f func(ctx context.Context, tenant uuid.UUID) KeyPolicy) *Service {
	s.keyPolicy = f
	return s
}

// WithEnabled lets a tenant turn registering keys off and returns s.
func (s *Service) WithEnabled(f func(ctx context.Context, tenant uuid.UUID) bool) *Service {
	s.enabled = f
	return s
}

// available is whether the caller may register a key now.
func (s *Service) available(ctx context.Context, c kernel.Caller) bool {
	return s.ceremony != nil && (s.enabled == nil || s.enabled(ctx, c.Tenant))
}

// relyingParty is the ceremony for the address the request came in on: a key works on one site only.
func (s *Service) relyingParty(ctx context.Context) webauthn.Ceremony {
	return webauthn.At(s.ceremony, tenantctx.Origin(ctx))
}

// WithWebAuthn turns security keys on with the given relying party and returns s.
func (s *Service) WithWebAuthn(c webauthn.Ceremony) *Service {
	s.ceremony = c
	return s
}

// WithSink makes every change atomic with its audit entry and returns s.
func (s *Service) WithSink(sink action.Sink) *Service {
	s.sink = sink
	return s
}

// change runs one change that checks a code. A wrong code is refused but its attempt count is kept
// (kernel.CommitDespite), or nothing would ever stop guessing.
func (s *Service) change(
	ctx context.Context,
	c kernel.Caller,
	fn func(ctx context.Context) (map[string][2]any, error),
) error {
	return kernel.Journal{
		Sink:     s.sink,
		Fallback: s.audit,
		Clock:    s.now,
	}.Change(
		ctx,
		c,
		AuditEntityUsers,
		c.Self,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			diff, err := fn(ctx)
			switch {
			case err == nil:
				return diff, nil
			case attemptCounts(err):
				return nil, kernel.CommitDespite{Err: mapErr(err)}
			default:
				return nil, mapErr(err)
			}
		},
	)
}

// New is the service over store. auditor records the changes (nil records nothing); now is the clock
// (nil: time.Now).
func New(repo MFARepository, auditor kernel.Auditor, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		repo:  repo,
		audit: auditor,
		now:   now,
	}
}

// own is the caller and the person behind them.
func (s *Service) own(ctx context.Context) (kernel.Caller, uuid.UUID, error) {
	c, err := kernel.Authenticated(ctx)
	if err != nil {
		return kernel.Caller{}, uuid.Nil, err
	}
	id, err := s.repo.AccountOf(ctx, c.Tenant, c.Self)
	if err != nil {
		return kernel.Caller{}, uuid.Nil, kernel.IdentityErr(err)
	}
	return c, id, nil
}

// Status is whether two-step sign-in is on and how many recovery codes are left.
func (s *Service) Status(ctx context.Context) (*MfaStatus, error) {
	_, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	on, left, err := s.repo.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	keys, err := s.repo.Keys(ctx, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	totp, err := s.repo.HasTOTP(ctx, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &MfaStatus{
		Enabled:           on,
		TOTP:              totp,
		RecoveryCodesLeft: int32(left),
		Webauthn:          keysOf(keys),
	}, nil
}

// Begin starts turning two-step sign-in on: the secret and the URI an authenticator app scans.
func (s *Service) Begin(ctx context.Context) (*MfaEnrollment, error) {
	_, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	email, err := s.repo.Email(ctx, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	secret, uri, err := s.repo.Begin(ctx, id, email, s.now())
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &MfaEnrollment{
		Secret:     secret,
		OtpauthUri: uri,
	}, nil
}

// Confirm finishes turning it on with the first code from the app; the recovery codes are in the
// answer once.
func (s *Service) Confirm(ctx context.Context, req *MfaCodeRequest) (*MfaRecoveryCodes, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	var codes []string
	err = s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		var err error
		codes, err = s.repo.Confirm(ctx, id, req.Code, s.now())
		return map[string][2]any{"mfa": {"off", "on"}}, err
	})
	if err != nil {
		return nil, err
	}
	return &MfaRecoveryCodes{Codes: codes}, nil
}

// Disable turns it off; it needs a current or recovery code.
func (s *Service) Disable(ctx context.Context, req *MfaCodeRequest) error {
	c, id, err := s.own(ctx)
	if err != nil {
		return err
	}
	return s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		return map[string][2]any{"mfa": {"on", "off"}}, s.repo.Disable(ctx, id, req.Code, s.now())
	})
}

// RegenerateRecoveryCodes replaces every recovery code; it needs a current or recovery code. It is
// audited (the old codes stop working, which is a change to how the account can be recovered), and
// the entry says that it happened, never what the codes are.
func (s *Service) RegenerateRecoveryCodes(
	ctx context.Context,
	req *MfaCodeRequest,
) (*MfaRecoveryCodes, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	var codes []string
	err = s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		var err error
		codes, err = s.repo.Regenerate(ctx, id, req.Code, s.now())
		return map[string][2]any{"recoveryCodes": {"replaced", "regenerated"}}, err
	})
	if err != nil {
		return nil, err
	}
	return &MfaRecoveryCodes{Codes: codes}, nil
}

// mapErr is the platform error for what the store returned: a wrong password is its own code (the
// identity mapping has none for it), a refused ceremony is webauthn_invalid.
func mapErr(err error) error {
	switch {
	case errors.Is(err, identity.ErrInvalidCredentials):
		return kernel.Err(http.StatusBadRequest, errcode.WrongPassword, "The password is wrong.")
	case errors.Is(err, identity.ErrLocked):
		return kernel.Err(http.StatusTooManyRequests, errcode.AccountLocked, err.Error())
	case errors.Is(err, webauthn.ErrVerification):
		return kernel.Err(
			http.StatusBadRequest,
			errcode.WebAuthnInvalid,
			"The security key could not be verified.",
		)
	default:
		return kernel.IdentityErr(err)
	}
}

func keyOf(k identity.WebAuthnKey) WebauthnKey {
	transports := k.Transports
	if transports == nil {
		transports = []string{}
	}
	return WebauthnKey{
		ID:             k.ID.String(),
		Name:           k.Name,
		CreatedAt:      k.CreatedAt,
		LastUsedAt:     k.LastUsedAt,
		Transports:     transports,
		BackupEligible: k.BackupEligible,
		Passkey:        k.Passwordless,
	}
}

func keysOf(keys []identity.WebAuthnKey) []WebauthnKey {
	out := make([]WebauthnKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, keyOf(k))
	}
	return out
}

// MaxKeyNameLength is the longest name a person may give a key.
const MaxKeyNameLength = 64

// DefaultKeyName names a key the person did not name.
const DefaultKeyName = "Security key"

func keyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return DefaultKeyName, nil
	case utf8.RuneCountInString(name) > MaxKeyNameLength:
		return "", action.Invalid("name", "The name is too long.")
	}
	return name, nil
}

var errWebAuthnOff = kernel.Err(
	http.StatusNotImplemented,
	errcode.WebAuthnDisabled,
	"Security keys are not available on this service.",
)

func (s *Service) webauthnUser(ctx context.Context, id uuid.UUID) (webauthn.User, error) {
	email, err := s.repo.Email(ctx, id)
	if err != nil {
		return webauthn.User{}, kernel.IdentityErr(err)
	}
	keys, err := s.repo.Keys(ctx, id)
	if err != nil {
		return webauthn.User{}, kernel.IdentityErr(err)
	}
	return webauthn.User{
		ID:          id[:],
		Name:        email,
		DisplayName: email,
		Credentials: credentialsOf(keys),
	}, nil
}

func credentialsOf(keys []identity.WebAuthnKey) []webauthn.Credential {
	out := make([]webauthn.Credential, 0, len(keys))
	for _, k := range keys {
		out = append(out, webauthn.Credential{
			ID:             k.CredentialID,
			PublicKey:      k.PublicKey,
			SignCount:      k.SignCount,
			Transports:     k.Transports,
			AAGUID:         k.AAGUID,
			BackupEligible: k.BackupEligible,
			BackupState:    k.BackupState,
		})
	}
	return out
}

// BeginWebauthn starts registering a key: the options the browser hands to the authenticator. The
// state is kept for five minutes and used once by ConfirmWebauthn.
func (s *Service) BeginWebauthn(
	ctx context.Context,
	req *WebauthnRegistrationBegin,
) (*WebauthnRegistrationOptions, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	if !s.available(ctx, c) {
		return nil, errWebAuthnOff
	}
	u, err := s.webauthnUser(ctx, id)
	if err != nil {
		return nil, err
	}
	passkey := req != nil && req.Passkey
	begin := s.relyingParty(ctx).BeginRegistration
	if passkey {
		begin = s.relyingParty(ctx).BeginPasskeyRegistration
	}
	options, session, err := begin(u)
	if err != nil {
		return nil, err
	}
	if err := s.repo.SaveRegistration(ctx, id, passkey, session, s.now()); err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &WebauthnRegistrationOptions{Options: options}, nil
}

// ConfirmWebauthn finishes a registration: it needs the account's password and, when it has a second
// factor, a code. The first second factor also brings the recovery codes, in the answer once.
func (s *Service) ConfirmWebauthn(
	ctx context.Context,
	req *WebauthnRegistrationRequest,
) (*WebauthnRegistered, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	if !s.available(ctx, c) {
		return nil, errWebAuthnOff
	}
	name, err := keyName(req.Name)
	if err != nil {
		return nil, err
	}
	u, err := s.webauthnUser(ctx, id)
	if err != nil {
		return nil, err
	}
	var (
		key      identity.WebAuthnKey
		recovery []string
	)
	err = s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		var err error
		key, recovery, err = s.repo.AddKey(
			ctx,
			id,
			Proof{Password: req.Password, Code: req.Code},
			name,
			func(session []byte, _ []webauthn.Credential) (webauthn.Credential, error) {
				cred, err := s.relyingParty(ctx).FinishRegistration(u, session, req.Credential)
				if err != nil || s.keyPolicy == nil {
					return cred, err
				}
				return cred, s.keyPolicy(ctx, c.Tenant).refuses(cred)
			},
			s.now(),
		)
		return map[string][2]any{"securityKey": {"", name}}, err
	})
	if err != nil {
		return nil, err
	}
	return &WebauthnRegistered{Key: keyOf(key), RecoveryCodes: recovery}, nil
}

// keyID reads a key's id from the path.
func keyID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, action.NotFound("security key")
	}
	return id, nil
}

// RenameWebauthn renames one of the caller's keys.
func (s *Service) RenameWebauthn(ctx context.Context, rawID string, req *WebauthnRename) error {
	c, id, err := s.own(ctx)
	if err != nil {
		return err
	}
	key, err := keyID(rawID)
	if err != nil {
		return err
	}
	name, err := keyName(req.Name)
	if err != nil {
		return err
	}
	return s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		old, err := s.nameOf(ctx, id, key)
		if err != nil {
			return nil, err
		}
		return map[string][2]any{"securityKey": {old, name}}, s.repo.RenameKey(ctx, id, key, name)
	})
}

// RemoveWebauthn deletes one of the caller's keys; it needs the password and a code, and the last
// second factor takes the recovery codes with it.
func (s *Service) RemoveWebauthn(ctx context.Context, rawID string, req *WebauthnProof) error {
	c, id, err := s.own(ctx)
	if err != nil {
		return err
	}
	key, err := keyID(rawID)
	if err != nil {
		return err
	}
	return s.change(ctx, c, func(ctx context.Context) (map[string][2]any, error) {
		old, err := s.nameOf(ctx, id, key)
		if err != nil {
			return nil, err
		}
		err = s.repo.RemoveKey(
			ctx,
			id,
			key,
			Proof{Password: req.Password, Code: req.Code},
			s.now(),
		)
		return map[string][2]any{"securityKey": {old, ""}}, err
	})
}

// nameOf is the key's current name, identity.ErrNotFound when the person has no such key.
func (s *Service) nameOf(ctx context.Context, id, key uuid.UUID) (string, error) {
	keys, err := s.repo.Keys(ctx, id)
	if err != nil {
		return "", err
	}
	for _, k := range keys {
		if k.ID == key {
			return k.Name, nil
		}
	}
	return "", identity.ErrNotFound
}

// StepUpOptions starts confirming a sensitive action with a security key: the request options the
// browser hands to navigator.credentials.get. The state is kept for five minutes, used once.
func (s *Service) StepUpOptions(ctx context.Context) (*WebauthnRegistrationOptions, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	if !s.available(ctx, c) {
		return nil, errWebAuthnOff
	}
	u, err := s.webauthnUser(ctx, id)
	if err != nil {
		return nil, err
	}
	options, session, err := s.relyingParty(ctx).BeginLogin(u)
	if errors.Is(err, webauthn.ErrNoCredentials) {
		return nil, mapErr(webauthn.ErrVerification)
	}
	if err != nil {
		return nil, err
	}
	if err := s.repo.SaveStepUp(ctx, id, session, s.now()); err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &WebauthnRegistrationOptions{Options: options}, nil
}

// StepUp finishes it: the assertion earns a one-use token that stands for a code in the next request
// that asks for one (disabling two-step sign-in, new recovery codes, adding or removing a key, deleting
// the workspace). It is valid for identity.StepUpProofTTL.
func (s *Service) StepUp(ctx context.Context, req *WebauthnAssertion) (*WebauthnStepUp, error) {
	c, id, err := s.own(ctx)
	if err != nil {
		return nil, err
	}
	if !s.available(ctx, c) {
		return nil, errWebAuthnOff
	}
	u, err := s.webauthnUser(ctx, id)
	if err != nil {
		return nil, err
	}
	token, err := s.repo.FinishStepUp(
		ctx,
		id,
		func(session []byte, _ []webauthn.Credential) (webauthn.Credential, error) {
			return s.relyingParty(ctx).FinishLogin(u, session, req.Credential)
		},
		s.now(),
	)
	if errors.Is(err, webauthn.ErrCloned) {
		slog.WarnContext(
			ctx,
			"webauthn: signature counter went backwards, the key may be cloned",
			standard.LogUserID, id,
		)
		return nil, mapErr(webauthn.ErrVerification)
	}
	if errors.Is(err, webauthn.ErrUnknownCredential) {
		return nil, mapErr(webauthn.ErrVerification)
	}
	if err != nil {
		return nil, mapErr(err)
	}
	return &WebauthnStepUp{
		Token:            token,
		ExpiresInSeconds: int32(identity.StepUpProofTTL.Seconds()),
	}, nil
}
