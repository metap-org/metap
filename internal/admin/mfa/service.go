// Package mfa is a person's own two-factor sign-in (roadmap 115 M3) as an administrative slice:
// turning it on and off, the recovery codes, its status. The factor and its TOTP arithmetic live in
// pkg/auth/identity; this slice is who may ask, in what order, and what is audited. An admin
// resetting someone else's factor is a user-administration operation and stays with the users
// service (it needs the owner and shared-identity guards).
package mfa

import (
	"context"
	"errors"
	"net/http"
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
)

// AuditEntityUsers is the audit entity a member's own account changes are recorded under.
const AuditEntityUsers = "meta_users"

type Service struct {
	store Store
	audit kernel.Auditor
	// sink, when set, makes a change and its audit entry one transaction on the shared database; nil
	// keeps "change, then record best-effort".
	sink action.Sink
	now  func() time.Time
	// ceremony runs the WebAuthn registrations; nil means this deployment has none configured.
	ceremony webauthn.Ceremony
	// enabled says whether the tenant lets its members register keys (auth.webauthnEnabled); nil: yes.
	enabled func(ctx context.Context, tenant uuid.UUID) bool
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
	return kernel.Change(
		ctx,
		kernel.Journal{
			Sink:     s.sink,
			Fallback: s.audit,
			Now:      s.now,
		},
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
func New(store Store, auditor kernel.Auditor, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		store: store,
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
	id, err := s.store.AccountOf(ctx, c.Tenant, c.Self)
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
	on, left, err := s.store.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	keys, err := s.store.Keys(ctx, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &MfaStatus{
		Enabled:           on,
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
	email, err := s.store.Email(ctx, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	secret, uri, err := s.store.Begin(ctx, id, email, s.now())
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
		codes, err = s.store.Confirm(ctx, id, req.Code, s.now())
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
		return map[string][2]any{"mfa": {"on", "off"}}, s.store.Disable(ctx, id, req.Code, s.now())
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
		codes, err = s.store.Regenerate(ctx, id, req.Code, s.now())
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
	email, err := s.store.Email(ctx, id)
	if err != nil {
		return webauthn.User{}, kernel.IdentityErr(err)
	}
	keys, err := s.store.Keys(ctx, id)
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
func (s *Service) BeginWebauthn(ctx context.Context) (*WebauthnRegistrationOptions, error) {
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
	options, session, err := s.ceremony.BeginRegistration(u)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveRegistration(ctx, id, session, s.now()); err != nil {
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
		key, recovery, err = s.store.AddKey(
			ctx,
			id,
			Proof{Password: req.Password, Code: req.Code},
			name,
			func(session []byte, _ []webauthn.Credential) (webauthn.Credential, error) {
				return s.ceremony.FinishRegistration(u, session, req.Credential)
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
		return map[string][2]any{"securityKey": {old, name}}, s.store.RenameKey(ctx, id, key, name)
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
		err = s.store.RemoveKey(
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
	keys, err := s.store.Keys(ctx, id)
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
