package signin

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// IdentityPool is the database accounts are in: tenancy.IdentityDB, or one pool.
type IdentityPool interface {
	identity.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// PgSignInRepository is the Postgres adapter: everything on the shared identity database except a member's address
// (the tenant's own, through the router) and the OIDC client secret (the secret store).
type PgSignInRepository struct {
	pool      IdentityPool
	router    *tenancy.Router
	policy    identity.PasswordPolicy
	lifecycle tenancy.WorkspaceLifecycle
}

// PgSignInRepository is checked against the interface at compile time.
var _ SignInRepository = (*PgSignInRepository)(nil)

// NewPgSignInRepository is the store over the shared database. lifecycle is the tenancy service's side of the
// workspace (cancelling a deletion); nil means none.
func NewPgSignInRepository(
	pool IdentityPool,
	router *tenancy.Router,
	policy identity.PasswordPolicy,
	lifecycle tenancy.WorkspaceLifecycle,
) *PgSignInRepository {
	return &PgSignInRepository{
		pool:      pool,
		router:    router,
		policy:    policy,
		lifecycle: tenancy.LifecycleOrNone(lifecycle),
	}
}

func (s *PgSignInRepository) Authenticate(
	ctx context.Context,
	email, password string,
	tenant *uuid.UUID,
	now time.Time,
) (*identity.Account, error) {
	return identity.Authenticate(ctx, s.pool, email, password, tenant, now)
}

func (s *PgSignInRepository) FindAccountByID(
	ctx context.Context,
	id uuid.UUID,
) (*identity.Account, error) {
	return identity.FindAccountByID(ctx, s.pool, id)
}

func (s *PgSignInRepository) FindAccountByEmail(
	ctx context.Context,
	email string,
) (*identity.Account, error) {
	return identity.FindAccountByEmail(ctx, s.pool, email)
}

func (s *PgSignInRepository) Memberships(
	ctx context.Context,
	person uuid.UUID,
) ([]identity.Membership, error) {
	return identity.Memberships(ctx, s.pool, person)
}

func (s *PgSignInRepository) AccountOf(
	ctx context.Context,
	tenant, member uuid.UUID,
) (uuid.UUID, error) {
	return identity.AccountOf(ctx, s.pool, tenant, member)
}
func (s *PgSignInRepository) OwnerID(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error) {
	return identity.OwnerID(ctx, s.pool, tenant)
}

func (s *PgSignInRepository) UserEmail(ctx context.Context, tenant, member uuid.UUID) string {
	tx, err := s.router.Begin(ctx, tenant)
	if err != nil {
		return ""
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	user, err := identity.FindUserByID(ctx, tx, tenant, member)
	if err != nil || user == nil {
		return ""
	}
	return user.Email
}

func (s *PgSignInRepository) VerifyCurrentPassword(
	ctx context.Context,
	person uuid.UUID,
	pw string,
	now time.Time,
) error {
	return identity.VerifyCurrentPassword(ctx, s.pool, person, pw, now)
}

func (s *PgSignInRepository) CheckPassword(
	ctx context.Context,
	person uuid.UUID,
	pw string,
	tenant uuid.UUID,
) error {
	if tenant == uuid.Nil {
		return identity.CheckPasswordPolicy(ctx, s.pool, person, pw, s.policy)
	}
	return identity.CheckPasswordPolicy(ctx, s.pool, person, pw, s.policy, tenant)
}

func (s *PgSignInRepository) RequiredPasswordLength(
	ctx context.Context,
	person, tenant uuid.UUID,
) (int, error) {
	return identity.RequiredPasswordLength(ctx, s.pool, person, s.policy, tenant)
}

func (s *PgSignInRepository) SetPassword(
	ctx context.Context,
	person uuid.UUID,
	pw string,
	now time.Time,
) error {
	return identity.SetPassword(ctx, s.pool, person, pw, now)
}

func (s *PgSignInRepository) PurgeSessions(ctx context.Context, now time.Time) error {
	return identity.PurgeSessions(ctx, s.pool, now)
}

func (s *PgSignInRepository) CreateSession(
	ctx context.Context,
	session identity.NewSession,
	now time.Time,
) (uuid.UUID, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	id, err := identity.CreateSession(ctx, tx, session, now)
	if err != nil {
		return uuid.Nil, err
	}
	// The sign-in and its audit entry are one transaction: a session never exists unrecorded.
	if err := audit.Enqueue(ctx, tx, signInEntry(session, id, now)); err != nil {
		return uuid.Nil, err
	}
	return id, tx.Commit(ctx)
}

// AuditEntitySessions is the audit entity a sign-in is recorded under; its parent is the member that
// signed in, so the member's history includes it.
const AuditEntitySessions = "meta_sessions"

// signInEntry is the audit entry of one sign-in: which session, how it was opened and from where. The
// secret of a sign-in (password, code, key) is never in it.
func signInEntry(session identity.NewSession, id uuid.UUID, now time.Time) audit.Entry {
	diff := audit.JsonObject{}
	set := func(field string, v any) {
		raw, err := json.Marshal(map[string]any{"before": nil, "after": v})
		if err == nil {
			diff[field] = raw
		}
	}
	set("signInMethod", session.Method)
	if session.IP != "" {
		set("ip", session.IP)
	}
	member := session.MemberID
	entity := "meta_users"
	return audit.Entry{
		TenantID:     session.TenantID,
		Entity:       AuditEntitySessions,
		RecordID:     id,
		Action:       audit.ActionCreate,
		ActorUserID:  &member,
		Diff:         diff,
		OccurredAt:   now,
		ParentEntity: &entity,
		ParentID:     &member,
	}
}

func (s *PgSignInRepository) RevokeSession(
	ctx context.Context,
	person, session uuid.UUID,
	now time.Time,
) error {
	return identity.RevokeSession(ctx, s.pool, person, session, now)
}

func (s *PgSignInRepository) ExtendSession(
	ctx context.Context,
	session uuid.UUID,
	ttl time.Duration,
	now time.Time,
) error {
	return identity.ExtendSession(ctx, s.pool, session, ttl, now)
}

func (s *PgSignInRepository) RecordSignIn(
	ctx context.Context,
	person, member, tenant uuid.UUID,
	now time.Time,
) error {
	return identity.RecordSignIn(ctx, s.pool, person, member, tenant, now)
}

func (s *PgSignInRepository) MFAEnabled(ctx context.Context, person uuid.UUID) (bool, error) {
	return identity.MFAEnabled(ctx, s.pool, person)
}

func (s *PgSignInRepository) SecondFactors(
	ctx context.Context,
	person uuid.UUID,
) (identity.SecondFactors, error) {
	return identity.SecondFactorsOf(ctx, s.pool, person)
}

func (s *PgSignInRepository) WebAuthnKeys(
	ctx context.Context,
	person uuid.UUID,
) ([]identity.WebAuthnKey, error) {
	return identity.WebAuthnKeys(ctx, s.pool, person)
}

func (s *PgSignInRepository) SaveCeremony(
	ctx context.Context,
	person uuid.UUID,
	kind string,
	session []byte,
	expires, now time.Time,
) error {
	return identity.SaveCeremony(ctx, s.pool, person, kind, session, expires, now)
}

func (s *PgSignInRepository) TakeCeremony(
	ctx context.Context,
	person uuid.UUID,
	kind string,
	now time.Time,
) ([]byte, error) {
	return identity.TakeCeremony(ctx, s.pool, person, kind, now)
}

func (s *PgSignInRepository) UseWebAuthnKey(
	ctx context.Context,
	person uuid.UUID,
	credentialID []byte,
	signCount uint32,
	backupState bool,
	now time.Time,
) error {
	return identity.UseWebAuthnKey(ctx, s.pool, person, credentialID, signCount, backupState, now)
}

func (s *PgSignInRepository) PurgeChallenges(ctx context.Context, now time.Time) error {
	return identity.PurgeChallenges(ctx, s.pool, now)
}

func (s *PgSignInRepository) CreateChallenge(
	ctx context.Context,
	person uuid.UUID,
	tenant *uuid.UUID,
	purpose string,
	now time.Time,
) (string, error) {
	return identity.CreateChallenge(ctx, s.pool, person, tenant, purpose, now)
}

func (s *PgSignInRepository) LookupChallenge(
	ctx context.Context,
	token, purpose string,
	now time.Time,
) (*identity.Challenge, error) {
	return identity.LookupChallenge(ctx, s.pool, token, purpose, now)
}
func (s *PgSignInRepository) FailChallenge(ctx context.Context, token string) error {
	return identity.FailChallenge(ctx, s.pool, token)
}
func (s *PgSignInRepository) ConsumeChallenge(ctx context.Context, token string) error {
	return identity.ConsumeChallenge(ctx, s.pool, token)
}

// VerifyMFA runs in its own transaction so a wrong code is counted (committed) although the call fails,
// while any other failure rolls back.
func (s *PgSignInRepository) VerifyMFA(
	ctx context.Context,
	person uuid.UUID,
	code string,
	now time.Time,
) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := identity.VerifyMFA(ctx, tx, person, code, now); err != nil {
		if identity.MFAAttemptCounts(err) {
			_ = tx.Commit(ctx) // keep the wrong-code count across sign-in attempts
		}
		return err
	}
	return tx.Commit(ctx)
}

func (s *PgSignInRepository) BeginMFAEnrollment(
	ctx context.Context,
	person uuid.UUID,
	account string,
	now time.Time,
) (string, string, error) {
	return identity.BeginMFAEnrollment(ctx, s.pool, person, account, now)
}

func (s *PgSignInRepository) ConfirmMFAEnrollment(
	ctx context.Context,
	person uuid.UUID,
	code string,
	now time.Time,
) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	codes, err := identity.ConfirmMFAEnrollment(ctx, tx, person, code, now)
	if err != nil {
		return nil, err
	}
	return codes, tx.Commit(ctx)
}

func (s *PgSignInRepository) PasskeyOwner(
	ctx context.Context,
	credentialID, userHandle []byte,
) (uuid.UUID, []identity.WebAuthnKey, error) {
	return identity.PasskeyOwner(ctx, s.pool, credentialID, userHandle)
}

func (s *PgSignInRepository) SaveAnonymousCeremony(
	ctx context.Context,
	kind string,
	session []byte,
	expires, now time.Time,
) (uuid.UUID, error) {
	return identity.SaveAnonymousCeremony(ctx, s.pool, kind, session, expires, now)
}

func (s *PgSignInRepository) TakeAnonymousCeremony(
	ctx context.Context,
	id uuid.UUID,
	kind string,
	now time.Time,
) ([]byte, error) {
	return identity.TakeAnonymousCeremony(ctx, s.pool, id, kind, now)
}

func (s *PgSignInRepository) EnrollWebAuthnKey(
	ctx context.Context,
	person uuid.UUID,
	key identity.WebAuthnKey,
	now time.Time,
) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := identity.AddWebAuthnKey(ctx, tx, person, key, now); err != nil {
		return nil, err
	}
	codes, err := identity.EnsureRecoveryCodes(ctx, tx, person)
	if err != nil {
		return nil, err
	}
	return codes, tx.Commit(ctx)
}

func (s *PgSignInRepository) FindInvitation(
	ctx context.Context,
	token string,
	now time.Time,
) (*identity.Invitation, error) {
	return identity.FindInvitation(ctx, s.pool, token, now)
}

func (s *PgSignInRepository) CanSetPasswordOnAccept(
	ctx context.Context,
	person, member uuid.UUID,
) (bool, error) {
	return identity.CanSetPasswordOnAccept(ctx, s.pool, person, member)
}

func (s *PgSignInRepository) AcceptInvitation(
	ctx context.Context,
	inv *identity.Invitation,
	setPassword bool,
	password, displayName string,
	now time.Time,
) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := identity.AcceptInvitation(ctx, tx, inv, now); err != nil {
		return err
	}
	if setPassword {
		if err := identity.SetPassword(ctx, tx, inv.AccountID, password, now); err != nil {
			return err
		}
	}
	if displayName != "" {
		if err := identity.UpdateMember(
			ctx,
			tx,
			inv.TenantID,
			inv.MemberID,
			displayName,
		); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PgSignInRepository) CreatePasswordReset(
	ctx context.Context,
	person uuid.UUID,
	now time.Time,
) (string, error) {
	return identity.CreatePasswordReset(ctx, s.pool, person, now)
}

func (s *PgSignInRepository) ResetPassword(
	ctx context.Context,
	token, password string,
	now time.Time,
	validate func(uuid.UUID) error,
) error {
	_, err := identity.ResetPasswordWithToken(ctx, s.pool, token, password, now, validate)
	return err
}

func (s *PgSignInRepository) CancelDeletionWithToken(
	ctx context.Context,
	token string,
	now time.Time,
) error {
	db := s.pool
	named := identity.TenantOfCancelToken(token)
	if named != uuid.Nil {
		// The workspace is suspended, so s.pool would refuse it.
		pool, err := s.router.IdentityPoolToReopen(ctx, named)
		if _, refused := errors.AsType[*tenancy.RouterError](err); refused {
			return identity.ErrCancelInvalid // deleted meanwhile, or never there
		}
		if err != nil {
			return err
		}
		db = pool
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tenant, err := identity.ConsumeDeletionCancelToken(ctx, tx, token, now)
	if err != nil {
		return err
	}
	if tenant == uuid.Nil {
		tenant = tenantctx.From(ctx) // a link from before they named their workspace
	}
	cancelled := s.lifecycle.CancelDeletion(ctx, tenant, now)
	if cancelled != nil && !errors.Is(cancelled, tenancy.ErrWrongState) {
		return cancelled
	}
	return errors.Join(cancelled, tx.Commit(ctx))
}

func (s *PgSignInRepository) SSOEnforcedFor(
	ctx context.Context,
	tenant, member uuid.UUID,
) (bool, error) {
	user, err := identity.FindUserByID(ctx, s.pool, tenant, member)
	if err != nil || user == nil {
		return false, err
	}
	return sso.SSOEnforcedFor(ctx, s.pool, user.Email)
}

func (s *PgSignInRepository) ConnectionForDomain(
	ctx context.Context,
	domain string,
) (*sso.Connection, error) {
	return sso.ConnectionForDomain(ctx, s.pool, domain)
}

func (s *PgSignInRepository) Connection(
	ctx context.Context,
	id uuid.UUID,
) (*sso.Connection, error) {
	return sso.ConnectionByID(ctx, s.pool, id)
}

func (s *PgSignInRepository) DefaultConnection(
	ctx context.Context,
	protocol string,
) (*sso.Connection, error) {
	return sso.DefaultConnection(ctx, s.pool, protocol)
}

func (s *PgSignInRepository) ClientSecret(ctx context.Context, ref string) (string, error) {
	return s.router.Secrets().GetSecret(ctx, ref)
}

func (s *PgSignInRepository) CreateSSOState(
	ctx context.Context,
	connection uuid.UUID,
	state, nonce, verifier string,
	now time.Time,
) error {
	return sso.CreateSSOState(ctx, s.pool, connection, state, nonce, verifier, now)
}

func (s *PgSignInRepository) ConsumeSSOState(
	ctx context.Context,
	state string,
	now time.Time,
) (*sso.SSOState, error) {
	return sso.ConsumeSSOState(ctx, s.pool, state, now)
}

func (s *PgSignInRepository) DomainVerifiedFor(
	ctx context.Context,
	connection uuid.UUID,
	address string,
) (bool, error) {
	return sso.DomainVerifiedFor(ctx, s.pool, connection, address)
}

func (s *PgSignInRepository) FindLinkedMember(
	ctx context.Context,
	tenant, connection uuid.UUID,
	subject string,
) (*identity.Member, error) {
	return identity.FindLinkedMember(ctx, s.pool, tenant, connection, subject)
}

func (s *PgSignInRepository) MemberByEmail(
	ctx context.Context,
	tenant uuid.UUID,
	email string,
) (*identity.Member, error) {
	return identity.MemberByEmail(ctx, s.pool, tenant, email)
}

func (s *PgSignInRepository) LinkIdentity(
	ctx context.Context,
	member, connection uuid.UUID,
	subject string,
) error {
	return identity.LinkIdentity(ctx, s.pool, member, connection, subject)
}

// AddExternalMember provisions the member, ties them to the connection's subject and gives the default
// role, in one transaction: a member left without the tie would be found by address on the next try.
func (s *PgSignInRepository) AddExternalMember(
	ctx context.Context,
	tenant uuid.UUID,
	in ExternalMember,
) (*identity.Member, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	m, _, err := identity.AddMember(ctx, tx, identity.NewMember{
		TenantID:     tenant,
		Email:        in.Email,
		AuthProvider: in.Provider,
	})
	if err != nil {
		return nil, err
	}
	if err := identity.LinkIdentity(ctx, tx, m.ID, in.Connection, in.Subject); err != nil {
		return nil, err
	}
	if in.DefaultRole != "" {
		if err := assignRole(ctx, tx, tenant, m.ID, in.Scope, in.DefaultRole); err != nil {
			return nil, err
		}
	}
	return m, tx.Commit(ctx)
}

func assignRole(
	ctx context.Context,
	db rolestore.DBTX,
	tenant, member uuid.UUID,
	scope permission.ScopeRef,
	role string,
) error {
	if scope.Type == "" {
		return rolestore.AssignRole(ctx, db, tenant, member, role, nil)
	}
	return rolestore.AssignScopedRole(ctx, db, tenant, member, permission.ScopedRole{
		Role:      role,
		ScopeType: scope.Type,
		ScopeID:   scope.ID,
	}, nil)
}

func (s *PgSignInRepository) RolesOf(
	ctx context.Context,
	tenant, member uuid.UUID,
	scope permission.ScopeRef,
) ([]string, error) {
	if scope.Type == "" {
		return rolestore.GetRolesForUser(ctx, s.pool, tenant, member)
	}
	scoped, err := rolestore.ScopedRolesForUser(ctx, s.pool, tenant, member)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, sr := range scoped {
		if sr.ScopeType == scope.Type && sr.ScopeID == scope.ID {
			out = append(out, sr.Role)
		}
	}
	return out, nil
}

func (s *PgSignInRepository) ScopedRolesOf(
	ctx context.Context,
	tenant, member uuid.UUID,
) ([]permission.ScopedRole, error) {
	return rolestore.ScopedRolesForUser(ctx, s.pool, tenant, member)
}

func (s *PgSignInRepository) AssignRole(
	ctx context.Context,
	tenant, member uuid.UUID,
	scope permission.ScopeRef,
	role string,
) error {
	return assignRole(ctx, s.pool, tenant, member, scope, role)
}

func (s *PgSignInRepository) RevokeRole(
	ctx context.Context,
	tenant, member uuid.UUID,
	scope permission.ScopeRef,
	role string,
) error {
	if scope.Type == "" {
		return rolestore.RevokeRole(ctx, s.pool, tenant, member, role)
	}
	return rolestore.RevokeScopedRole(ctx, s.pool, tenant, member, role, scope.Type, scope.ID)
}

func (s *PgSignInRepository) FindProviderMember(
	ctx context.Context,
	tenant uuid.UUID,
	provider, subject string,
) (*identity.Member, error) {
	return identity.FindProviderMember(ctx, s.pool, tenant, provider, subject)
}

func (s *PgSignInRepository) LinkProvider(
	ctx context.Context,
	member uuid.UUID,
	provider, subject string,
) error {
	return identity.LinkProvider(ctx, s.pool, member, provider, subject)
}

func (s *PgSignInRepository) AddProviderMember(
	ctx context.Context,
	tenant uuid.UUID,
	provider string,
	who *sso.Person,
) (*identity.Member, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	m, _, err := identity.AddMember(ctx, tx, identity.NewMember{
		TenantID:    tenant,
		Email:       who.Email,
		DisplayName: who.Name,
	})
	if err != nil {
		return nil, err
	}
	if err := identity.LinkProvider(ctx, tx, m.ID, provider, who.Subject); err != nil {
		return nil, err
	}
	return m, tx.Commit(ctx)
}

func (s *PgSignInRepository) PendingInvitation(
	ctx context.Context,
	member uuid.UUID,
	now time.Time,
) (*identity.Invitation, error) {
	return identity.PendingInvitation(ctx, s.pool, member, now)
}
