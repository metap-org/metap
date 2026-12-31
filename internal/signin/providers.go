package signin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/config"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// Outside is the providers of the deployment (sso.Provider): who is tied to one.
type Outside interface {
	FindProviderMember(
		ctx context.Context,
		tenant uuid.UUID,
		provider, subject string,
	) (*identity.Member, error)
	LinkProvider(ctx context.Context, member uuid.UUID, provider, subject string) error
	// AddProviderMember makes an active member without a password, tied to the subject.
	AddProviderMember(
		ctx context.Context,
		tenant uuid.UUID,
		provider string,
		who *sso.Person,
	) (*identity.Member, error)
	PendingInvitation(
		ctx context.Context,
		member uuid.UUID,
		now time.Time,
	) (*identity.Invitation, error)
}

// ProviderPath is where a provider's routes are: /auth/with/{key}/start and /callback.
const ProviderPath = "/auth/with/"

// providerStates makes the id a sign-in's state row carries for a provider, as other rows carry that of a connection.
var providerStates = uuid.MustParse("5f0f3c5e-0f5b-4c57-9d1c-7c2f9f0f7a11")

// Purpose is why somebody goes to a provider.
type Purpose string

const (
	ToSignIn Purpose = ""
	// ToLink ties the account of somebody who is signed in here to the provider.
	ToLink Purpose = " link"
	// ToConfirm has somebody who is signed in prove it once more, at the accounts service. The session they get says so.
	ToConfirm Purpose = " again"
)

// signedInAgain is how old the sign-in may be that a ToConfirm brings. It is more than somebody needs to come back.
const signedInAgain = 10 * time.Minute

func stateOf(p *sso.Provider, why Purpose) uuid.UUID {
	return uuid.NewSHA1(providerStates, []byte(p.Key+string(why)))
}

// WithProviders lets people sign in through providers of the deployment and returns s.
func (s *Service) WithProviders(providers ...*sso.Provider) *Service {
	s.providers = providers
	return s
}

// Provider is the provider with that key.
func (s *Service) Provider(key string) (*sso.Provider, error) {
	for _, p := range s.providers {
		if p.Key == key {
			return p, nil
		}
	}
	return nil, errSSONotSetUp()
}

// Here is the origin of the address the request came in on.
func (s *Service) Here(ctx context.Context) string {
	if origin := tenantctx.Origin(ctx); origin != "" {
		return origin
	}
	return strings.TrimRight(s.publicURL, "/")
}

func (s *Service) returnTo(ctx context.Context, p *sso.Provider) string {
	return s.Here(ctx) + ProviderPath + p.Key + "/callback"
}

// StartProvider begins a sign-in through p.
func (s *Service) StartProvider(
	ctx context.Context,
	p *sso.Provider,
	why Purpose,
) (*SSOStart, error) {
	if s.publicURL == "" {
		return nil, errSSONotSetUp()
	}
	url, state, nonce, verifier, err := p.AuthorizeURL(ctx, s.returnTo(ctx, p), why == ToConfirm)
	if err != nil {
		slog.WarnContext(
			ctx,
			"sign-in: a provider cannot be reached",
			"provider",
			p.Key,
			standard.LogError,
			err,
		)
		return nil, errSSOUnreachable()
	}
	if err := s.repo.CreateSSOState(
		ctx,
		stateOf(p, why),
		state,
		nonce,
		verifier,
		s.now(),
	); err != nil {
		return nil, err
	}
	return &SSOStart{RedirectURL: url, State: state, Protocol: sso.ProviderOIDC}, nil
}

// ProviderReturn is a browser that came back from a provider.
type ProviderReturn struct {
	OIDCCallbackRequest
	// Member is who is signed in here already, uuid.Nil for nobody. Only a sign-in that started as a link uses it.
	Member uuid.UUID
}

// ProviderDone is a finished return: an Outcome, or CompanyURL where the workspace has this person sign in instead.
type ProviderDone struct {
	Outcome    *Outcome
	Linked     bool
	CompanyURL string
}

// ProviderCallback verifies the provider's answer and signs the person in.
func (s *Service) ProviderCallback(
	ctx context.Context,
	p *sso.Provider,
	req ProviderReturn,
	c Client,
) (*ProviderDone, error) {
	if req.IdPError {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.SSOFailed,
			"The sign-in was refused or stopped.",
			nil,
		)
	}
	st, err := s.repo.ConsumeSSOState(ctx, req.State, s.now())
	if err != nil {
		return nil, errSSOState()
	}
	if !req.SameBrowser {
		return nil, errSSOOtherBrowser()
	}
	why := ToSignIn
	switch st.Connection {
	case stateOf(p, ToSignIn):
	case stateOf(p, ToLink):
		why = ToLink
	case stateOf(p, ToConfirm):
		why = ToConfirm
	default:
		return nil, errSSOState()
	}
	who, err := p.Verify(ctx, s.returnTo(ctx, p), req.Code, st.Nonce, st.PKCEVerifier)
	if err != nil {
		slog.WarnContext(
			ctx,
			"sign-in: the answer of a provider",
			"provider",
			p.Key,
			standard.LogError,
			err,
		)
		return nil, errSSOUnverified()
	}
	if why == ToConfirm && s.now().Sub(who.SignedIn) > signedInAgain {
		// The browser may have left out that it has to be again.
		return nil, errSSOUnverified()
	}
	tenant := tenantctx.From(ctx)
	member, err := s.repo.FindProviderMember(ctx, tenant, p.Key, who.Subject)
	if err != nil {
		return nil, err
	}
	if why == ToLink {
		return s.link(ctx, p, who, member, req.Member)
	}
	if member == nil {
		if member, err = s.meet(ctx, tenant, p, who); err != nil {
			return nil, err
		}
	}
	if member.Status == identity.StatusInvited {
		if member, err = s.join(ctx, tenant, member, who); err != nil {
			return nil, err
		}
	}
	if member.Status != identity.StatusActive {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.AccountDisabled,
			"This account is disabled.",
			nil,
		)
	}
	if p.Accounts {
		how := identity.SignInAccount
		if why == ToConfirm {
			how = identity.SignInAccountAgain
		}
		return s.enter(ctx, tenant, member, who, c, how)
	}
	return s.passed(ctx, tenant, member, c)
}

func (s *Service) link(
	ctx context.Context,
	p *sso.Provider,
	who *sso.Person,
	tied *identity.Member,
	member uuid.UUID,
) (*ProviderDone, error) {
	if member == uuid.Nil {
		return nil, serviceErr(http.StatusUnauthorized, errcode.Unauthorized, "Sign in first.", nil)
	}
	if tied == nil || tied.ID != member {
		if err := s.repo.LinkProvider(ctx, member, p.Key, who.Subject); err != nil {
			if errors.Is(err, identity.ErrAlreadyMember) {
				return nil, serviceErr(http.StatusConflict, errcode.AlreadyMember,
					"Another account signs in with this one already.", nil)
			}
			return nil, err
		}
	}
	return &ProviderDone{Linked: true}, nil
}

// meet finds the member with the person's proven address, or makes one where the provider may, and ties them to the
// subject. Whoever proves an address could also have a new password sent to it.
func (s *Service) meet(
	ctx context.Context,
	tenant uuid.UUID,
	p *sso.Provider,
	who *sso.Person,
) (*identity.Member, error) {
	if !who.Proven {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.EmailNotProven,
			"This provider does not run the mailbox of your address, so it cannot open an account with it.",
			nil,
		)
	}
	m, err := s.repo.MemberByEmail(ctx, tenant, who.Email)
	if errors.Is(err, identity.ErrNotFound) && p.Creates {
		return s.repo.AddProviderMember(ctx, tenant, p.Key, who)
	}
	if errors.Is(err, identity.ErrNotFound) ||
		(m != nil && m.AuthProvider == identity.ServiceAccountProvider) {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.NoTenantAccess,
			"This account has no access here.",
			nil,
		)
	}
	if err != nil {
		return nil, err
	}
	return m, s.repo.LinkProvider(ctx, m.ID, p.Key, who.Subject)
}

// join accepts the open invitation of a person who proved to be the one invited.
func (s *Service) join(
	ctx context.Context,
	tenant uuid.UUID,
	m *identity.Member,
	who *sso.Person,
) (*identity.Member, error) {
	now := s.now()
	inv, err := s.repo.PendingInvitation(ctx, m.ID, now)
	if err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, InvitationError(identity.ErrInvitationInvalid)
	}
	inv.TenantID = tenant
	name := ""
	if m.DisplayName == "" {
		name = who.Name
	}
	if err := s.repo.AcceptInvitation(ctx, inv, false, "", name, now); err != nil {
		return nil, InvitationError(err)
	}
	joined := *m
	joined.Status = identity.StatusActive
	return &joined, nil
}

// enter opens a workspace for somebody the accounts service signed in, under the rules of that workspace.
func (s *Service) enter(
	ctx context.Context,
	tenant uuid.UUID,
	member *identity.Member,
	who *sso.Person,
	c Client,
	how string,
) (*ProviderDone, error) {
	m := identity.Membership{MemberID: member.ID, TenantID: tenant}
	if refused := s.RequirePasswordAllowed(ctx, m); refused != nil {
		_, domain, _ := strings.Cut(member.Email, "@")
		conn, err := s.repo.ConnectionForDomain(ctx, domain)
		if err != nil || conn == nil {
			return nil, refused
		}
		return &ProviderDone{
			CompanyURL: s.Here(ctx) + "/auth/sso/" + conn.ID.String() + "/start",
		}, nil
	}
	if !who.SecondFactor && s.tenantCfg(ctx, tenant).GetBool(config.AuthRequireMFA) {
		return nil, serviceErr(http.StatusForbidden, errcode.SecondFactorNeeded,
			"This workspace needs an account with a second factor.", nil)
	}
	g, err := s.Issue(ctx, member.AccountID, m, c, how)
	if err != nil {
		return nil, err
	}
	return &ProviderDone{Outcome: &Outcome{Session: g}}, nil
}

// passed goes on after a public provider as after a password: it knows who somebody is, but not the second factor that
// they set up here.
func (s *Service) passed(
	ctx context.Context,
	tenant uuid.UUID,
	member *identity.Member,
	c Client,
) (*ProviderDone, error) {
	m := identity.Membership{MemberID: member.ID, TenantID: tenant}
	account := &identity.Account{ID: member.AccountID, Email: member.Email, Status: member.Status}
	out, err := s.afterFirstFactor(ctx, account, m, c, s.now(), identity.SignInSSO)
	if err != nil {
		return nil, err
	}
	return &ProviderDone{Outcome: out}, nil
}
