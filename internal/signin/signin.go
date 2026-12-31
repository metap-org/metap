// Package signin is how a person gets a session: the password sign-in and its second factor, the
// tenant switch, a password change that hands out a fresh session, and the session row and token
// every sign-in path (password, invitation, signup, SSO) ends in. It is plain Go (roadmap 118): no
// net/http. A failure is a *crud.ServiceError; what the HTTP layer keeps is cookies, redirects and
// the response body, and it takes what to put in them from a Grant.
package signin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/auth/webauthn"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// SignInRepository is everything the sign-in service reads and writes: people and their passwords, sessions,
// second-factor challenges, invitations, resets and signups, and a tenant's single sign-on settings.
// It is one interface so the service can be tried with an in-memory fake (a test that needs only some
// of it embeds the interface and implements the rest as it needs); PgSignInRepository is the Postgres adapter and
// each method is the identity, sso, rolestore or tenancy call of the same name. Errors are theirs, which
// the service maps onto the envelope (rules.go).
type SignInRepository interface {
	People
	Sessions
	Challenges
	Joining
	Federation
	Outside
}

// People is who can sign in and how they prove it.
type People interface {
	Authenticate(
		ctx context.Context,
		email, password string,
		tenant *uuid.UUID,
		now time.Time,
	) (*identity.Account, error)
	FindAccountByID(ctx context.Context, id uuid.UUID) (*identity.Account, error)
	FindAccountByEmail(ctx context.Context, email string) (*identity.Account, error)
	Memberships(ctx context.Context, person uuid.UUID) ([]identity.Membership, error)
	// AccountOf is the person behind a member (identity.ErrNotFound: none).
	AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error)
	OwnerID(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error)
	// UserEmail is a member's address through the tenant's own database ("" when there is none).
	UserEmail(ctx context.Context, tenant, member uuid.UUID) string
	// VerifyCurrentPassword is a re-authentication: a wrong password counts toward the lockout.
	VerifyCurrentPassword(
		ctx context.Context,
		person uuid.UUID,
		password string,
		now time.Time,
	) error
	// CheckPassword is nil when password passes the deployment's policy (tenant, when not uuid.Nil,
	// adds that tenant's own).
	CheckPassword(ctx context.Context, person uuid.UUID, password string, tenant uuid.UUID) error
	RequiredPasswordLength(ctx context.Context, person uuid.UUID, tenant uuid.UUID) (int, error)
	SetPassword(ctx context.Context, person uuid.UUID, password string, now time.Time) error
}

// Sessions are the rows every sign-in path ends in.
type Sessions interface {
	PurgeSessions(ctx context.Context, now time.Time) error
	CreateSession(
		ctx context.Context,
		_ identity.NewSession,
		now time.Time,
	) (uuid.UUID, error)
	RevokeSession(ctx context.Context, person, session uuid.UUID, now time.Time) error
	ExtendSession(ctx context.Context, session uuid.UUID, ttl time.Duration, now time.Time) error
	RecordSignIn(ctx context.Context, person, member, tenant uuid.UUID, now time.Time) error
}

// Challenges are the second step of a sign-in (roadmap 115 M3).
type Challenges interface {
	MFAEnabled(ctx context.Context, person uuid.UUID) (bool, error)
	// SecondFactors says which kinds of second factor the person has.
	SecondFactors(ctx context.Context, person uuid.UUID) (identity.SecondFactors, error)
	// WebAuthnKeys, SaveCeremony and TakeCeremony are the security-key side of a sign-in step;
	// UseWebAuthnKey records the key that was used.
	WebAuthnKeys(ctx context.Context, person uuid.UUID) ([]identity.WebAuthnKey, error)
	SaveCeremony(
		ctx context.Context,
		person uuid.UUID,
		kind string,
		session []byte,
		expires, now time.Time,
	) error
	TakeCeremony(
		ctx context.Context,
		person uuid.UUID,
		kind string,
		now time.Time,
	) ([]byte, error)
	UseWebAuthnKey(
		ctx context.Context,
		person uuid.UUID,
		credentialID []byte,
		signCount uint32,
		backupState bool,
		now time.Time,
	) error
	PurgeChallenges(ctx context.Context, now time.Time) error
	CreateChallenge(
		ctx context.Context,
		person uuid.UUID,
		tenant *uuid.UUID,
		purpose string,
		now time.Time,
	) (string, error)
	LookupChallenge(
		ctx context.Context,
		token, purpose string,
		now time.Time,
	) (*identity.Challenge, error)
	FailChallenge(ctx context.Context, token string) error
	ConsumeChallenge(ctx context.Context, token string) error
	// VerifyMFA checks a code; a wrong one is counted across attempts even though the call fails.
	VerifyMFA(ctx context.Context, person uuid.UUID, code string, now time.Time) error
	BeginMFAEnrollment(
		ctx context.Context,
		person uuid.UUID,
		account string,
		now time.Time,
	) (secret, uri string, err error)
	// ConfirmMFAEnrollment turns the factor on and returns the recovery codes, all or nothing.
	ConfirmMFAEnrollment(
		ctx context.Context,
		person uuid.UUID,
		code string,
		now time.Time,
	) ([]string, error)
	// PasskeyOwner is the account a passkey assertion names and its keys (identity.ErrNotFound when the
	// credential is not a passwordless key of that account).
	PasskeyOwner(
		ctx context.Context,
		credentialID, userHandle []byte,
	) (uuid.UUID, []identity.WebAuthnKey, error)
	SaveAnonymousCeremony(
		ctx context.Context,
		kind string,
		session []byte,
		expires, now time.Time,
	) (uuid.UUID, error)
	TakeAnonymousCeremony(
		ctx context.Context,
		id uuid.UUID,
		kind string,
		now time.Time,
	) ([]byte, error)
	// EnrollWebAuthnKey stores a verified key as the person's first second factor and returns the recovery
	// codes, all or nothing.
	EnrollWebAuthnKey(
		ctx context.Context,
		person uuid.UUID,
		key identity.WebAuthnKey,
		now time.Time,
	) ([]string, error)
}

// Joining is how a person gets an account or a way back into one: invitations, password resets,
// and a workspace's deletion being called off.
type Joining interface {
	FindInvitation(ctx context.Context, token string, now time.Time) (*identity.Invitation, error)
	CanSetPasswordOnAccept(ctx context.Context, person, member uuid.UUID) (bool, error)
	// AcceptInvitation activates the member, sets the password (when setPassword) and the display name
	// (when not empty): all or none.
	AcceptInvitation(
		ctx context.Context,
		inv *identity.Invitation,
		setPassword bool,
		password, displayName string,
		now time.Time,
	) error

	CreatePasswordReset(ctx context.Context, person uuid.UUID, now time.Time) (string, error)
	// ResetPassword sets the password from a reset token, after validate approves it.
	ResetPassword(
		ctx context.Context,
		token, password string,
		now time.Time,
		validate func(person uuid.UUID) error,
	) error

	// CancelDeletionWithToken uses the token and reopens the workspace it is for. When the workspace could not
	// be reopened, because the tenancy service did not answer, the token still works.
	CancelDeletionWithToken(ctx context.Context, token string, now time.Time) error
}

// Federation is a tenant's single sign-on: its connections (one per identity provider), the state a
// sign-in carries, and the members a connection's subject maps to.
type Federation interface {
	// SSOEnforcedFor reports whether the member's address is in a domain an enforced connection proved:
	// then a password or a passkey does not sign them in.
	SSOEnforcedFor(ctx context.Context, tenant, member uuid.UUID) (bool, error)
	// ConnectionForDomain is the enabled connection that has proved it owns domain (nil: none).
	ConnectionForDomain(ctx context.Context, domain string) (*sso.Connection, error)
	// Connection is the connection with that id, enabled or not (nil: none).
	Connection(ctx context.Context, id uuid.UUID) (*sso.Connection, error)
	// DefaultConnection is the oldest tenant-wide connection of protocol (nil: none): what the routes
	// from before connections sign in through.
	DefaultConnection(ctx context.Context, protocol string) (*sso.Connection, error)
	// ClientSecret is the OIDC client secret a configuration's reference points at.
	ClientSecret(ctx context.Context, ref string) (string, error)
	CreateSSOState(
		ctx context.Context,
		connection uuid.UUID,
		state, nonce, verifier string,
		now time.Time,
	) error
	ConsumeSSOState(ctx context.Context, state string, now time.Time) (*sso.SSOState, error)
	DomainVerifiedFor(ctx context.Context, connection uuid.UUID, address string) (bool, error)

	FindLinkedMember(
		ctx context.Context,
		tenant, connection uuid.UUID,
		subject string,
	) (*identity.Member, error)
	MemberByEmail(ctx context.Context, tenant uuid.UUID, email string) (*identity.Member, error)
	LinkIdentity(ctx context.Context, member, connection uuid.UUID, subject string) error
	// AddExternalMember provisions a member for a connection's subject, with defaultRole when not empty.
	AddExternalMember(
		ctx context.Context,
		tenant uuid.UUID,
		in ExternalMember,
	) (*identity.Member, error)
	// RolesOf, AssignRole and RevokeRole act on the roles held across the tenant (scope zero) or
	// inside one scope.
	RolesOf(
		ctx context.Context,
		tenant, member uuid.UUID,
		scope permission.ScopeRef,
	) ([]string, error)
	AssignRole(
		ctx context.Context,
		tenant, member uuid.UUID,
		scope permission.ScopeRef,
		role string,
	) error
	RevokeRole(
		ctx context.Context,
		tenant, member uuid.UUID,
		scope permission.ScopeRef,
		role string,
	) error
	// ScopedRolesOf is every role the member holds inside some scope.
	ScopedRolesOf(ctx context.Context, tenant, member uuid.UUID) ([]permission.ScopedRole, error)
}

// ExternalMember is a person an identity provider signs in for the first time.
type ExternalMember struct {
	Email string
	// Provider is the protocol ("oidc" or "saml"), kept as the member's auth provider.
	Provider    string
	Connection  uuid.UUID
	Subject     string
	DefaultRole string
	// Scope is where DefaultRole is held: zero for the whole tenant.
	Scope permission.ScopeRef
}

// ErrNotTokenIssuer: this service verifies tokens but holds no signing key.
var ErrNotTokenIssuer = errors.New("this service does not issue tokens; log in at the token issuer")

// MintSession signs a session token for member of tenant (ErrNotTokenIssuer when this service cannot).
type MintSession func(tenant, member uuid.UUID, ttlSeconds uint64, sessionID string) (string, error)

// TenantConfig is the cache-first read of a tenant's effective configuration.
type TenantConfig func(ctx context.Context, tenant uuid.UUID) *config.EffectiveConfig

// Service is every way a person signs in, and what follows: a second step, an SSO round trip, a
// passkey, a session. New takes what it cannot run without; the With methods add what a deployment
// may not have.
type Service struct {
	repo      SignInRepository
	mint      MintSession
	tenantCfg TenantConfig
	// mailer sends the account emails; its methods are safe on nil (they send none).
	mailer *mail.Mailer
	// ceremony checks security-key sign-ins; nil means none, and a second step offers only a code.
	ceremony webauthn.Ceremony
	// publicURL is the origin people reach this service at (the SSO callback is publicURL +
	// /auth/sso/callback); "" turns SSO off.
	publicURL string
	providers []*sso.Provider
	clock     func() time.Time
}

// New is the sign-in service over repo (NewPgSignInRepository in a deployment).
func New(repo SignInRepository, mint MintSession, tenantCfg TenantConfig) *Service {
	return &Service{
		repo:      repo,
		mint:      mint,
		tenantCfg: tenantCfg,
	}
}

// WithMailer sends the account emails through m and returns s.
func (s *Service) WithMailer(m *mail.Mailer) *Service {
	s.mailer = m
	return s
}

// relyingParty is the ceremony for the address the request came in on: a key works on one site only.
func (s *Service) relyingParty(ctx context.Context) webauthn.Ceremony {
	return webauthn.At(s.ceremony, tenantctx.Origin(ctx))
}

// WithWebAuthn checks security keys and passkeys with c and returns s.
func (s *Service) WithWebAuthn(c webauthn.Ceremony) *Service {
	s.ceremony = c
	return s
}

// WithPublicURL is the origin people reach this service at (SSO needs it) and returns s.
func (s *Service) WithPublicURL(url string) *Service {
	s.publicURL = url
	return s
}

// WithClock replaces time.Now (tests) and returns s.
func (s *Service) WithClock(now func() time.Time) *Service {
	s.clock = now
	return s
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// Client is what the service records about where a sign-in came from.
type Client struct {
	IP        string
	UserAgent string
}

// Grant is a session that was just created: the token, and what the HTTP layer needs to set the
// cookies that carry it.
type Grant struct {
	Token    string
	TenantID uuid.UUID
	// TTLSeconds is the session token's lifetime.
	TTLSeconds uint64
	// AbsoluteMaxSeconds caps how long the session may be renewed after StartedAt.
	AbsoluteMaxSeconds uint64
	StartedAt          time.Time
	// RecoveryCodes are shown once, when a required-MFA enrolment finishes the sign-in.
	RecoveryCodes []string
}

// Issue creates the session row for membership m, mints its token and records the sign-in. It is
// what every sign-in path ends in; a fresh session's absolute-lifetime clock starts now.
func (s *Service) Issue(
	ctx context.Context,
	accountID uuid.UUID,
	m identity.Membership,
	c Client,
	method string,
) (*Grant, error) {
	now := s.now()
	_ = s.repo.PurgeSessions(ctx, now)
	cfg := s.tenantCfg(ctx, m.TenantID)
	ttl := cfg.GetU64(config.AuthSessionTTLSeconds)
	sessionID, err := s.repo.CreateSession(ctx, identity.NewSession{
		AccountID: accountID,
		MemberID:  m.MemberID,
		TenantID:  m.TenantID,
		TTL:       time.Duration(ttl) * time.Second,
		IP:        c.IP,
		UserAgent: c.UserAgent,
		Method:    method,
		MaxActive: int(cfg.GetU64(config.AuthMaxConcurrentSessions)),
	}, now)
	if err != nil {
		return nil, err
	}
	token, err := s.mint(m.TenantID, m.MemberID, ttl, sessionID.String())
	if err != nil {
		if errors.Is(err, ErrNotTokenIssuer) {
			return nil, serviceErr(
				http.StatusNotImplemented,
				errcode.NotTokenIssuer,
				err.Error(),
				nil,
			)
		}
		return nil, err
	}
	if err := s.repo.RecordSignIn(ctx, accountID, m.MemberID, m.TenantID, now); err != nil {
		return nil, err
	}
	return &Grant{
		Token:              token,
		TenantID:           m.TenantID,
		TTLSeconds:         ttl,
		AbsoluteMaxSeconds: cfg.GetU64(config.AuthSessionAbsoluteMaxSeconds),
		StartedAt:          now,
	}, nil
}

// Challenge is the second step a sign-in still needs: the token to post back with a code.
type Challenge struct {
	Token    string
	TenantID uuid.UUID
	// Methods are the ways the second step can be answered: "totp", "webauthn", "recovery". Empty on a
	// setup challenge.
	Methods []string
}

// Outcome is where a password sign-in stands. Exactly one field is set.
type Outcome struct {
	Session *Grant
	// SelectTenant: the person belongs to several tenants and named none; post again with one.
	SelectTenant []identity.Membership
	// MFARequired: post the challenge token and a code to LoginMFA.
	MFARequired *Challenge
	// MFASetupRequired: the tenant demands a second factor the person has not set up.
	MFASetupRequired *Challenge
}

type LoginRequest struct {
	Email    string
	Password string
	TenantID *uuid.UUID
}

// Login signs a person in (roadmap 113). The password is checked against the identity; the session
// then lands in one tenant: the one asked for, else the person's only or last used tenant.
func (s *Service) Login(ctx context.Context, req LoginRequest, c Client) (*Outcome, error) {
	now := s.now()
	// The account is looked up in the database of the tenant the session will be for, never another.
	if req.TenantID != nil {
		ctx = tenantctx.With(ctx, *req.TenantID)
	}
	ident, err := s.repo.Authenticate(ctx, req.Email, req.Password, req.TenantID, now)
	if err != nil {
		return nil, IdentityError(err)
	}
	memberships, err := s.repo.Memberships(ctx, ident.ID)
	if err != nil {
		return nil, err
	}
	m, outcome, err := s.choose(ctx, memberships, req.TenantID, ident.LastTenantID)
	if err != nil || outcome != nil {
		return outcome, err
	}
	return s.proceed(ctx, ident, m, c, now)
}

// choose picks the membership a sign-in lands in: m when one fits, otherwise the Outcome that asks the
// person to choose (SelectTenant) or the error saying there is nothing to choose.
func (s *Service) choose(
	ctx context.Context,
	memberships []identity.Membership,
	tenant, last *uuid.UUID,
) (identity.Membership, *Outcome, error) {
	m, ok := identity.PickMembership(memberships, tenant, last)
	m.TenantID = tenantctx.Or(ctx, m.TenantID)
	if ok {
		return m, nil, nil
	}
	switch {
	case len(memberships) == 0:
		return m, nil, serviceErr(
			http.StatusForbidden,
			errcode.NoTenantAccess,
			"This account has no access to any active tenant.",
			nil,
		)
	case tenant != nil:
		return m, nil, serviceErr(
			http.StatusForbidden,
			errcode.NoTenantAccess,
			"This account has no access to that tenant.",
			nil,
		)
	}
	return m, &Outcome{SelectTenant: memberships}, nil
}

// proceed is what follows "the password was right": SSO enforcement, the second factor, the session.
func (s *Service) proceed(
	ctx context.Context,
	ident *identity.Account,
	m identity.Membership,
	c Client,
	now time.Time,
) (*Outcome, error) {
	if err := s.RequirePasswordAllowed(ctx, m); err != nil {
		return nil, err
	}
	return s.afterFirstFactor(ctx, ident, m, c, now, identity.SignInPassword)
}

// afterFirstFactor asks for the second factor, or opens the session.
func (s *Service) afterFirstFactor(
	ctx context.Context,
	ident *identity.Account,
	m identity.Membership,
	c Client,
	now time.Time,
	method string,
) (*Outcome, error) {
	if ch, setup, err := s.mfaGate(ctx, ident, m, now); err != nil {
		return nil, err
	} else if ch != nil {
		if setup {
			return &Outcome{MFASetupRequired: ch}, nil
		}
		return &Outcome{MFARequired: ch}, nil
	}
	g, err := s.Issue(ctx, ident.ID, m, c, method)
	if err != nil {
		return nil, err
	}
	return &Outcome{Session: g}, nil
}

// LoginAfterPassword continues a sign-in whose password was already proven (signup verification):
// the same SSO, second-factor and session steps Login runs after it.
func (s *Service) LoginAfterPassword(
	ctx context.Context,
	ident *identity.Account,
	m identity.Membership,
	c Client,
) (*Outcome, error) {
	return s.proceed(ctx, ident, m, c, s.now())
}

// RequirePasswordAllowed refuses a password (or passkey) sign-in of a member whose address is in a
// domain an enforced connection proved, unless the member is the tenant's owner: the way back in when
// the identity provider is broken. Members with other addresses keep their password.
func (s *Service) RequirePasswordAllowed(ctx context.Context, m identity.Membership) error {
	enforced, err := s.repo.SSOEnforcedFor(ctx, m.TenantID, m.MemberID)
	if err != nil {
		return err
	}
	if !enforced {
		return nil
	}
	owner, err := s.repo.OwnerID(ctx, m.TenantID)
	if err != nil {
		return err
	}
	if owner == m.MemberID {
		return nil
	}
	return serviceErr(
		http.StatusForbidden,
		errcode.SSORequired,
		"Addresses in this domain sign in through the workspace's identity provider.",
		nil,
	)
}

// callerIdentity is the identity behind the caller's token; a token whose subject is not a person
// (a service principal) is refused.
func (s *Service) callerIdentity(
	ctx context.Context,
	rc *permission.RequestContext,
) (uuid.UUID, error) {
	notPerson := serviceErr(
		http.StatusForbidden,
		errcode.Forbidden,
		"This token does not belong to a person.",
		nil,
	)
	tenantID, err1 := uuid.Parse(rc.TenantID)
	userID, err2 := uuid.Parse(rc.UserID)
	if err1 != nil || err2 != nil {
		return uuid.Nil, notPerson
	}
	id, err := s.repo.AccountOf(ctx, tenantID, userID)
	if errors.Is(err, identity.ErrNotFound) {
		return uuid.Nil, notPerson
	}
	return id, err
}

// ChangePassword sets the caller's own password. It revokes every session of the person (all
// tenants, all devices) and hands this one a fresh session.
func (s *Service) ChangePassword(
	ctx context.Context,
	caller *permission.RequestContext,
	current, next string,
	c Client,
) (*Grant, error) {
	accountID, err := s.callerIdentity(ctx, caller)
	if err != nil {
		return nil, err
	}
	// A wrong current password counts toward the same lockout as a sign-in: a stolen session must
	// not be a way to guess the password.
	switch err := s.repo.VerifyCurrentPassword(ctx, accountID, current, s.now()); {
	case errors.Is(err, identity.ErrInvalidCredentials):
		return nil, serviceErr(
			http.StatusBadRequest,
			errcode.WrongPassword,
			"The current password is wrong.",
			nil,
		)
	case err != nil:
		return nil, IdentityError(err)
	}
	if err := s.repo.CheckPassword(ctx, accountID, next, uuid.Nil); err != nil {
		return nil, IdentityError(err)
	}
	if err := s.repo.SetPassword(ctx, accountID, next, s.now()); err != nil {
		return nil, IdentityError(err)
	}
	tenantID, _ := uuid.Parse(caller.TenantID)
	userID, _ := uuid.Parse(caller.UserID)
	return s.Issue(ctx, accountID, identity.Membership{
		MemberID: userID,
		TenantID: tenantID,
	}, c, identity.SignInPassword)
}

// EndSession revokes the caller's session on the server, so a copied token stops working. Best
// effort: with no session row there is nothing to end.
func (s *Service) EndSession(ctx context.Context, caller *permission.RequestContext) {
	if caller == nil || caller.SessionID == "" {
		return
	}
	sid, err := uuid.Parse(caller.SessionID)
	if err != nil {
		return
	}
	tenant, _ := uuid.Parse(caller.TenantID)
	user, _ := uuid.Parse(caller.UserID)
	if ident, err := s.repo.AccountOf(ctx, tenant, user); err == nil {
		_ = s.repo.RevokeSession(ctx, ident, sid, s.now())
	}
}

func isNotIssuer(err error) bool { return errors.Is(err, ErrNotTokenIssuer) }
