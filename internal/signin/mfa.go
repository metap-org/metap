package signin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// mfaGate sits between "the password was right" and "mint a session" (roadmap 115 M3): a person
// with a second factor gets a challenge to answer, a person without one in a tenant that requires
// MFA gets one to enrol through. setup says which. Both nil means no second step is needed.
func (s *Service) mfaGate(
	ctx context.Context,
	ident *identity.Account,
	m identity.Membership,
	now time.Time,
) (ch *Challenge, setup bool, err error) {
	factors, err := s.repo.SecondFactors(ctx, ident.ID)
	if err != nil {
		return nil, false, err
	}
	purpose := ""
	switch {
	case factors.Any():
		purpose = identity.ChallengeSignIn
	case s.tenantCfg(ctx, m.TenantID).GetBool(config.AuthRequireMFA):
		purpose, setup = identity.ChallengeSetup, true
	default:
		return nil, false, nil
	}
	_ = s.repo.PurgeChallenges(ctx, now)
	tenant := m.TenantID
	token, err := s.repo.CreateChallenge(ctx, ident.ID, &tenant, purpose, now)
	if err != nil {
		return nil, false, err
	}
	var methods []string
	if !setup {
		methods = s.methods(ctx, factors, m.TenantID)
	}
	return &Challenge{
		Token:    token,
		TenantID: m.TenantID,
		Methods:  methods,
	}, setup, nil
}

// webauthnOn is whether security keys can be used for tenant: the deployment has a relying party and
// the tenant has not turned them off.
func (s *Service) webauthnOn(ctx context.Context, tenant uuid.UUID) bool {
	return s.ceremony != nil && s.tenantCfg(ctx, tenant).GetBool(config.AuthWebAuthnEnabled)
}

// methods lists how the person can answer a second step. A recovery code always works.
func (s *Service) methods(
	ctx context.Context,
	f identity.SecondFactors,
	tenant uuid.UUID,
) []string {
	var out []string
	if f.TOTP {
		out = append(out, MethodTOTP)
	}
	if f.WebAuthn > 0 && s.webauthnOn(ctx, tenant) {
		out = append(out, MethodWebAuthn)
	}
	return append(out, MethodRecovery)
}

// The second-step methods a challenge offers.
const (
	MethodTOTP     = "totp"
	MethodWebAuthn = "webauthn"
	MethodRecovery = "recovery"
)

func webauthnInvalid() error {
	return serviceErr(
		http.StatusUnauthorized,
		errcode.WebAuthnInvalid,
		"The security key could not be verified.",
		nil,
	)
}

// LoginWebAuthnOptions starts answering a sign-in challenge with a security key: the request options
// the browser hands to navigator.credentials.get. The state is kept for five minutes, used once.
func (s *Service) LoginWebAuthnOptions(ctx context.Context, token string) ([]byte, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSignIn, now)
	if err != nil {
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	if !s.webauthnOn(ctx, m.TenantID) {
		return nil, serviceErr(
			http.StatusNotImplemented,
			errcode.WebAuthnDisabled,
			"Security keys are not available here.",
			nil,
		)
	}
	u, err := s.webauthnUser(ctx, ch.AccountID)
	if err != nil {
		return nil, err
	}
	options, session, err := s.relyingParty(ctx).BeginLogin(u)
	if errors.Is(err, webauthn.ErrNoCredentials) {
		return nil, webauthnInvalid()
	}
	if err != nil {
		return nil, err
	}
	err = s.repo.SaveCeremony(
		ctx, ch.AccountID, identity.CeremonyLogin, session, now.Add(webauthn.CeremonyTTL), now,
	)
	if err != nil {
		return nil, err
	}
	return options, nil
}

// LoginWebAuthn is the second step answered with a security key: the challenge token plus the
// authenticator's assertion. A refusal counts against the challenge like a wrong code.
func (s *Service) LoginWebAuthn(
	ctx context.Context,
	token string,
	credential []byte,
	c Client,
) (*Grant, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSignIn, now)
	if err != nil {
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	if !s.webauthnOn(ctx, m.TenantID) {
		return nil, webauthnInvalid()
	}
	fail := func() (*Grant, error) {
		_ = s.repo.FailChallenge(ctx, token)
		return nil, webauthnInvalid()
	}
	session, err := s.repo.TakeCeremony(ctx, ch.AccountID, identity.CeremonyLogin, now)
	if errors.Is(err, identity.ErrWebAuthnCeremony) {
		return fail()
	}
	if err != nil {
		return nil, err
	}
	u, err := s.webauthnUser(ctx, ch.AccountID)
	if err != nil {
		return nil, err
	}
	used, err := s.relyingParty(ctx).FinishLogin(u, session, credential)
	if errors.Is(err, webauthn.ErrCloned) {
		logCloned(ctx, ch.AccountID[:])
		return fail()
	}
	if errors.Is(err, webauthn.ErrVerification) ||
		errors.Is(err, webauthn.ErrUnknownCredential) {
		return fail()
	}
	if err != nil {
		return nil, err
	}
	err = s.repo.UseWebAuthnKey(
		ctx, ch.AccountID, used.ID, used.SignCount, used.BackupState, now,
	)
	if errors.Is(err, identity.ErrStaleSignCount) {
		logCloned(ctx, ch.AccountID[:])
		return fail()
	}
	if err != nil {
		return nil, err
	}
	_ = s.repo.ConsumeChallenge(ctx, token)
	return s.Issue(ctx, ch.AccountID, m, c, identity.SignInPasswordKey)
}

func (s *Service) webauthnUser(ctx context.Context, person uuid.UUID) (webauthn.User, error) {
	ident, err := s.repo.FindAccountByID(ctx, person)
	if err != nil {
		return webauthn.User{}, err
	}
	keys, err := s.repo.WebAuthnKeys(ctx, person)
	if err != nil {
		return webauthn.User{}, err
	}
	creds := make([]webauthn.Credential, 0, len(keys))
	for _, k := range keys {
		creds = append(creds, webauthn.Credential{
			ID:             k.CredentialID,
			PublicKey:      k.PublicKey,
			SignCount:      k.SignCount,
			Transports:     k.Transports,
			AAGUID:         k.AAGUID,
			BackupEligible: k.BackupEligible,
			BackupState:    k.BackupState,
		})
	}
	return webauthn.User{
		ID:          person[:],
		Name:        ident.Email,
		DisplayName: ident.Email,
		Credentials: creds,
	}, nil
}

// membershipFor finds the identity's membership in the challenge's tenant, still active.
func (s *Service) membershipFor(
	ctx context.Context,
	c *identity.Challenge,
) (identity.Membership, error) {
	noAccess := serviceErr(
		http.StatusForbidden,
		errcode.NoTenantAccess,
		"This account has no access to that tenant.",
		nil,
	)
	ms, err := s.repo.Memberships(ctx, c.AccountID)
	if err != nil {
		return identity.Membership{}, err
	}
	tenant := tenantctx.Or(ctx, uuid.Nil)
	if c.TenantID != nil {
		tenant = *c.TenantID
	}
	m, ok := identity.PickMembership(ms, &tenant, nil)
	if !ok {
		return identity.Membership{}, noAccess
	}
	return m, nil
}

// LoginMFA is the second step of a sign-in: the challenge token plus a TOTP or recovery code.
func (s *Service) LoginMFA(ctx context.Context, token, code string, c Client) (*Grant, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSignIn, now)
	if err != nil {
		return nil, MFAError(err)
	}
	if err := s.repo.VerifyMFA(ctx, ch.AccountID, code, now); err != nil {
		if errors.Is(err, identity.ErrMFAInvalidCode) {
			_ = s.repo.FailChallenge(ctx, token)
		}
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	_ = s.repo.ConsumeChallenge(ctx, token)
	return s.Issue(ctx, ch.AccountID, m, c, identity.SignInPasswordCode)
}

// MFASetupStart begins enrolment for a person the tenant forces to have a second factor.
func (s *Service) MFASetupStart(
	ctx context.Context,
	token string,
) (secret, otpauthURI string, err error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSetup, now)
	if err != nil {
		return "", "", MFAError(err)
	}
	ident, err := s.repo.FindAccountByID(ctx, ch.AccountID)
	if err != nil {
		return "", "", err
	}
	secret, otpauthURI, err = s.repo.BeginMFAEnrollment(ctx, ch.AccountID, ident.Email, now)
	if err != nil {
		return "", "", MFAError(err)
	}
	return secret, otpauthURI, nil
}

// MFASetupConfirm checks the first code, turns the factor on and finishes the sign-in that was
// waiting on it; the recovery codes come back once, in the Grant.
func (s *Service) MFASetupConfirm(
	ctx context.Context,
	token, code string,
	c Client,
) (*Grant, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSetup, now)
	if err != nil {
		return nil, MFAError(err)
	}
	codes, err := s.repo.ConfirmMFAEnrollment(ctx, ch.AccountID, code, now)
	if err != nil {
		if errors.Is(err, identity.ErrMFAInvalidCode) {
			_ = s.repo.FailChallenge(ctx, token)
		}
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	_ = s.repo.ConsumeChallenge(ctx, token)
	g, err := s.Issue(ctx, ch.AccountID, m, c, identity.SignInPasswordCode)
	if err != nil {
		return nil, err
	}
	g.RecoveryCodes = codes
	return g, nil
}

// WebAuthnSetupStart begins registering a key for a person the tenant forces to have a second factor:
// the creation options the browser hands to navigator.credentials.create.
func (s *Service) WebAuthnSetupStart(ctx context.Context, token string) ([]byte, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSetup, now)
	if err != nil {
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	if !s.webauthnOn(ctx, m.TenantID) {
		return nil, serviceErr(
			http.StatusNotImplemented,
			errcode.WebAuthnDisabled,
			"Security keys are not available here.",
			nil,
		)
	}
	u, err := s.webauthnUser(ctx, ch.AccountID)
	if err != nil {
		return nil, err
	}
	options, session, err := s.relyingParty(ctx).BeginRegistration(u)
	if err != nil {
		return nil, err
	}
	err = s.repo.SaveCeremony(
		ctx, ch.AccountID, identity.CeremonyRegister, session, now.Add(webauthn.CeremonyTTL), now,
	)
	if err != nil {
		return nil, err
	}
	return options, nil
}

// WebAuthnSetupConfirm finishes that registration, turns the key on as the person's second factor and
// finishes the sign-in that was waiting on it; the recovery codes come back once, in the Grant. A
// refusal counts against the challenge like a wrong code.
func (s *Service) WebAuthnSetupConfirm(
	ctx context.Context,
	token string,
	credential []byte,
	c Client,
) (*Grant, error) {
	now := s.now()
	ch, err := s.repo.LookupChallenge(ctx, token, identity.ChallengeSetup, now)
	if err != nil {
		return nil, MFAError(err)
	}
	m, err := s.membershipFor(ctx, ch)
	if err != nil {
		return nil, err
	}
	if !s.webauthnOn(ctx, m.TenantID) {
		return nil, webauthnInvalid()
	}
	fail := func() (*Grant, error) {
		_ = s.repo.FailChallenge(ctx, token)
		return nil, webauthnInvalid()
	}
	session, err := s.repo.TakeCeremony(ctx, ch.AccountID, identity.CeremonyRegister, now)
	if errors.Is(err, identity.ErrWebAuthnCeremony) {
		return fail()
	}
	if err != nil {
		return nil, err
	}
	u, err := s.webauthnUser(ctx, ch.AccountID)
	if err != nil {
		return nil, err
	}
	cred, err := s.relyingParty(ctx).FinishRegistration(u, session, credential)
	if errors.Is(err, webauthn.ErrVerification) {
		return fail()
	}
	if err != nil {
		return nil, err
	}
	codes, err := s.repo.EnrollWebAuthnKey(ctx, ch.AccountID, identity.WebAuthnKey{
		Name:           "Security key",
		CredentialID:   cred.ID,
		PublicKey:      cred.PublicKey,
		SignCount:      cred.SignCount,
		Transports:     cred.Transports,
		AAGUID:         cred.AAGUID,
		BackupEligible: cred.BackupEligible,
		BackupState:    cred.BackupState,
	}, now)
	if errors.Is(err, identity.ErrWebAuthnDuplicate) {
		return fail()
	}
	if err != nil {
		return nil, err
	}
	_ = s.repo.ConsumeChallenge(ctx, token)
	g, err := s.Issue(ctx, ch.AccountID, m, c, identity.SignInPasswordKey)
	if err != nil {
		return nil, err
	}
	g.RecoveryCodes = codes
	return g, nil
}
