package signin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
)

// Passkey sign-in (roadmap 131): the person is not known when it begins, the authenticator names them,
// and a passkey that verified the person is both factors, so there is no second step.

// passkeyOn is whether tenant lets people sign in with a passkey: keys are on there
// (auth.webauthnEnabled) and so is this way in (auth.passkeyLoginEnabled).
func (s *Service) passkeyOn(ctx context.Context, tenant uuid.UUID) bool {
	return s.webauthnOn(ctx, tenant) &&
		s.d.Effective(ctx, tenant).GetBool(config.AuthPasskeyLoginEnabled)
}

// PasskeyOptions starts a passkey sign-in: the request options the browser hands to
// navigator.credentials.get (no credential is named, so the device offers its passkeys), and the id of
// the waiting ceremony to post back. Nothing here depends on who asks.
func (s *Service) PasskeyOptions(ctx context.Context) (uuid.UUID, []byte, error) {
	if s.d.WebAuthn == nil {
		return uuid.Nil, nil, serviceErr(
			http.StatusNotImplemented,
			errcode.WebAuthnDisabled,
			"Security keys are not available here.",
			nil,
		)
	}
	now := s.now()
	options, session, err := s.d.WebAuthn.BeginPasskeyLogin()
	if err != nil {
		return uuid.Nil, nil, err
	}
	id, err := s.repo.SaveAnonymousCeremony(
		ctx, identity.CeremonyLogin, session, now.Add(webauthn.CeremonyTTL), now,
	)
	if errors.Is(err, identity.ErrWebAuthnBusy) {
		return uuid.Nil, nil, serviceErr(
			http.StatusServiceUnavailable,
			errcode.ServiceBusy,
			err.Error(),
			nil,
		)
	}
	if err != nil {
		return uuid.Nil, nil, err
	}
	return id, options, nil
}

// PasskeyLogin finishes it: the ceremony id and the authenticator's assertion, and the tenant when the
// caller names one. Every refusal of the assertion is the same webauthn_invalid, so nothing tells an
// unknown key from a wrong signature.
func (s *Service) PasskeyLogin(
	ctx context.Context,
	ceremony uuid.UUID,
	credential []byte,
	tenant *uuid.UUID,
	c Client,
) (*Outcome, error) {
	if s.d.WebAuthn == nil {
		return nil, webauthnInvalid()
	}
	now := s.now()
	session, err := s.repo.TakeAnonymousCeremony(ctx, ceremony, identity.CeremonyLogin, now)
	if errors.Is(err, identity.ErrWebAuthnCeremony) {
		return nil, webauthnInvalid()
	}
	if err != nil {
		return nil, err
	}
	find := func(credentialID, userHandle []byte) (webauthn.User, error) {
		account, _, err := s.repo.PasskeyOwner(ctx, credentialID, userHandle)
		if errors.Is(err, identity.ErrNotFound) {
			return webauthn.User{}, webauthn.ErrUnknownCredential
		}
		if err != nil {
			return webauthn.User{}, err
		}
		return s.webauthnUser(ctx, account)
	}
	user, used, err := s.d.WebAuthn.FinishPasskeyLogin(find, session, credential)
	if errors.Is(err, webauthn.ErrCloned) {
		logCloned(user.ID)
		return nil, webauthnInvalid()
	}
	if errors.Is(err, webauthn.ErrVerification) ||
		errors.Is(err, webauthn.ErrUnknownCredential) {
		return nil, webauthnInvalid()
	}
	if err != nil {
		return nil, err
	}
	account, err := uuid.FromBytes(user.ID)
	if err != nil {
		return nil, webauthnInvalid()
	}
	err = s.repo.UseWebAuthnKey(ctx, account, used.ID, used.SignCount, used.BackupState, now)
	if err != nil {
		return nil, err
	}
	memberships, err := s.repo.Memberships(ctx, account)
	if err != nil {
		return nil, err
	}
	m, outcome, err := s.choose(ctx, memberships, tenant, nil)
	if err != nil {
		return nil, err
	}
	if outcome != nil {
		// More than one tenant and none named: asking the person to choose would need the assertion
		// kept for the next call. An account has one membership today (a database holds one tenant), so
		// the caller names the tenant (body or X-Tenant-ID) instead.
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.NoTenantAccess,
			"Name the tenant to sign in to.",
			nil,
		)
	}
	g, err := s.passkeyIssue(ctx, account, m, c)
	if err != nil {
		return nil, err
	}
	return &Outcome{Session: g}, nil
}

// passkeyIssue is what follows a verified passkey: the tenant must allow this way in (and SSO enforced
// closes it, as it closes the password), and there is no second step.
func (s *Service) passkeyIssue(
	ctx context.Context,
	account uuid.UUID,
	m identity.Membership,
	c Client,
) (*Grant, error) {
	if err := s.RequirePasswordAllowed(ctx, m); err != nil {
		return nil, err
	}
	if !s.passkeyOn(ctx, m.TenantID) {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.PasskeyDisabled,
			"This workspace does not allow signing in with a passkey.",
			nil,
		)
	}
	return s.Issue(ctx, account, m, c, identity.SignInPasskey)
}

// logCloned records that a key's signature counter went backwards, which means the key may have been
// copied. The sign-in is refused with the same answer as any bad assertion, so this log line (the user
// handle is the account id's bytes) is the only place an operator can see it.
func logCloned(userHandle []byte) {
	account, err := uuid.FromBytes(userHandle)
	if err != nil {
		return
	}
	slog.Warn(
		"webauthn: signature counter went backwards, the key may be cloned",
		standard.LogUserID, account,
	)
}
