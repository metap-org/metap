// Package users is a tenant's people (roadmap 113-115) as an administrative slice: the members, their
// roles (tenant-wide and on one scope), invitations, passwords, two-step resets and service accounts.
// types.go, rules.go (the wire form, the guards' arithmetic), service.go (the repository interface: the shared identity
// database and the tenant's own role tables) with its Postgres adapter, and this file, which only
// orchestrates. Anything that creates access outliving the moment (a person, a service account, a
// role, a password or MFA reset) is refused to a vendor's support session (kernel.Gate.AdminDurable).
package users

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// UserRepository is a tenant's people: the members and their passwords on the shared identity database, and the
// roles they hold in the tenant's own. Writes run on the transaction of the unit of work in ctx when
// there is one (kernel.IdentityDB, Router), so a change and its audit entry are one transaction. Errors
// are identity's and rolestore's, which the service maps onto the envelope.
type UserRepository interface {
	// --- members (shared database)
	Members(
		ctx context.Context,
		tenant uuid.UUID,
		q identity.ListQuery,
	) ([]identity.Member, int, error)
	Member(ctx context.Context, tenant, id uuid.UUID) (*identity.Member, error)
	// MemberByEmail is the member with this address, whatever their status (identity.ErrNotFound: none).
	MemberByEmail(ctx context.Context, tenant uuid.UUID, email string) (*identity.Member, error)
	// DomainScope is the scope whose single sign-on has proved the domain of email; zero when no
	// connection of a scope has.
	DomainScope(ctx context.Context, email string) (permission.ScopeRef, error)
	// Add makes the member (and the person, when the address is new); created says whether it did.
	Add(ctx context.Context, in identity.NewMember) (m *identity.Member, created bool, err error)
	Rename(ctx context.Context, tenant, id uuid.UUID, displayName string) error
	SetStatus(ctx context.Context, tenant, id uuid.UUID, status string, now time.Time) error
	Remove(ctx context.Context, tenant, id uuid.UUID, now time.Time) error
	// PendingInvitation is the member's invitation that has not been used or expired (nil: none).
	PendingInvitation(
		ctx context.Context,
		member uuid.UUID,
		now time.Time,
	) (*identity.Invitation, error)
	// CheckInviteLimits is identity.ErrInviteLimit when by may not send email one more invitation.
	CheckInviteLimits(
		ctx context.Context,
		by *uuid.UUID,
		email string,
		now time.Time,
		limits identity.InviteLimits,
	) error
	// NewInvitation, within limits, makes a fresh invitation for an invited member and says whether the person has to
	// choose a password when accepting.
	NewInvitation(
		ctx context.Context,
		tenant uuid.UUID,
		m *identity.Member,
		by *uuid.UUID,
		now time.Time,
		limits identity.InviteLimits,
	) (token string, inv *identity.Invitation, newAccount bool, err error)
	// CheckPassword is nil when password passes the deployment's policy; tenant (may be uuid.Nil) adds
	// that tenant's own policy.
	CheckPassword(ctx context.Context, person uuid.UUID, password string, tenant uuid.UUID) error
	SetPassword(ctx context.Context, person uuid.UUID, password string, now time.Time) error
	DisableMFA(ctx context.Context, person uuid.UUID) error
	CreateServiceAccount(
		ctx context.Context,
		tenant uuid.UUID,
		name string,
		by *uuid.UUID,
	) (*identity.Member, error)
	ServiceAccounts(ctx context.Context, tenant uuid.UUID) ([]identity.Member, error)

	// --- roles (the tenant's own database)
	KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error)
	// InviterName is how the caller signs an invitation: their display name, else their email ("" for
	// a subject that is not a person).
	InviterName(ctx context.Context, c kernel.Caller) string
	RolesOf(
		ctx context.Context,
		tenant uuid.UUID,
		members []uuid.UUID,
	) (map[uuid.UUID][]string, map[uuid.UUID][]permission.ScopedRole, error)
	// WithRole is who holds the role tenant-wide.
	WithRole(ctx context.Context, tenant uuid.UUID, role string) ([]uuid.UUID, error)
	// Grant gives the member each role tenant-wide.
	Grant(ctx context.Context, tenant, member uuid.UUID, roles []string, by *uuid.UUID) error
	// ChangeRole gives (assign) or takes away a tenant-wide role and returns what the member then holds.
	ChangeRole(
		ctx context.Context,
		tenant, member uuid.UUID,
		role string,
		assign bool,
		by *uuid.UUID,
	) ([]string, error)
	// ChangeScopedRole is ChangeRole for a role held only on one scope; it returns what the member then
	// holds on scopes.
	ChangeScopedRole(
		ctx context.Context,
		tenant uuid.UUID,
		member uuid.UUID,
		_ permission.ScopedRole,
		assign bool,
		by *uuid.UUID,
	) ([]permission.ScopedRole, error)
	RevokeAll(ctx context.Context, tenant, member uuid.UUID) error
	ScopeMembers(
		ctx context.Context,
		tenant uuid.UUID,
		scopeType, scopeID string,
	) ([]rolestore.ScopeMember, error)
}

// Owners is the tenant's owner, who other admins may not touch (roadmap 115 M8).
type Owners interface {
	// Ensure is the tenant's owner (uuid.Nil: none yet), assigning one the first time anything asks.
	Ensure(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error)
	// Guard refuses an action on the owner by anyone but the owner.
	Guard(ctx context.Context, c kernel.Caller, target uuid.UUID, what string) error
}

// Notifier emails an invitation (mail.Mailer does; nil sends nothing and the answer carries the link).
type Notifier interface {
	Link(path, token string) string
	SendInvitation(ctx context.Context, inv mail.Invitation) error
}

// reasonRolesFailed is why a member just added is taken out again.
const reasonRolesFailed = "the roles could not be assigned"

type Service struct {
	repo    UserRepository
	owners  Owners
	notify  Notifier
	gate    kernel.Gate
	journal kernel.Journal
	limits  identity.InviteLimits
}

// New is the service over store. owners says who the tenant's owner is; notify emails invitations (nil
// sends nothing, and the answer carries the link instead); deps carry the clock, the audit sink and the
// caller checks.
func New(
	repo UserRepository,
	owners Owners,
	notify Notifier,
	gate kernel.Gate,
	journal kernel.Journal,
) *Service {
	return &Service{
		repo:    repo,
		owners:  owners,
		notify:  notify,
		gate:    gate,
		journal: journal,
	}
}

// WithInviteLimits binds the admins of a scope to limits and returns s. Those of the workspace have none.
func (s *Service) WithInviteLimits(limits identity.InviteLimits) *Service {
	s.limits = limits
	return s
}

// limitsOf is the limits on what c invites.
func (s *Service) limitsOf(c kernel.Caller) identity.InviteLimits {
	if c.RC.IsAdmin() {
		return identity.InviteLimits{}
	}
	return s.limits
}

// users converts members, attaching their roles.
func (s *Service) users(
	ctx context.Context,
	tenant uuid.UUID,
	ms []identity.Member,
) ([]*User, error) {
	ids := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	roles, scoped, err := s.repo.RolesOf(ctx, tenant, ids)
	if err != nil {
		return nil, err
	}
	owner, err := s.owners.Ensure(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out := make([]*User, len(ms))
	for i, m := range ms {
		var inv *identity.Invitation
		if m.Status == identity.StatusInvited {
			if p, err := s.repo.PendingInvitation(ctx, m.ID, s.journal.Now()); err == nil {
				inv = p
			}
		}
		out[i] = view(m, roles[m.ID], scoped[m.ID], m.ID == owner, inv)
	}
	return out, nil
}

func (s *Service) user(ctx context.Context, tenant, id uuid.UUID) (*User, error) {
	m, err := s.repo.Member(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	users, err := s.users(ctx, tenant, []identity.Member{*m})
	if err != nil {
		return nil, err
	}
	return users[0], nil
}

// userOr is user with identity's errors mapped onto the envelope.
func (s *Service) userOr(ctx context.Context, tenant, id uuid.UUID) (*User, error) {
	u, err := s.user(ctx, tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return u, nil
}

func (s *Service) List(ctx context.Context, req *ListUsersRequest) (*ListUsersResponse, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	q := identity.ListQuery{
		Search: req.Search,
		Status: req.Status,
		Offset: int(req.Offset),
		Limit:  int(req.Limit),
	}
	if role := strings.TrimSpace(req.Role); role != "" {
		if q.IDs, err = s.repo.WithRole(ctx, c.Tenant, role); err != nil {
			return nil, err
		}
	}
	ms, total, err := s.repo.Members(ctx, c.Tenant, q)
	if err != nil {
		return nil, err
	}
	users, err := s.users(ctx, c.Tenant, ms)
	if err != nil {
		return nil, err
	}
	return &ListUsersResponse{
		Users: users,
		Total: int32(total),
	}, nil
}

func (s *Service) Get(ctx context.Context, req *UserIdRequest) (*User, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	return s.userOr(ctx, c.Tenant, id)
}

// checkRoles is nil when every role is in the tenant's catalog.
func (s *Service) checkRoles(ctx context.Context, tenant uuid.UUID, roles []string) error {
	known, err := s.repo.KnownRoles(ctx, tenant)
	if err != nil {
		return err
	}
	return kernel.UnknownRoles(known, roles)
}

// Create adds a member with a password (or, for a person who already has an account, just a
// membership). A new person with no password could never sign in, which is what Invite is for.
func (s *Service) Create(ctx context.Context, req *CreateUserRequest) (*CreateUserResponse, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	roles := kernel.Dedupe(req.Roles)
	if err := s.checkRoles(ctx, c.Tenant, roles); err != nil {
		return nil, err
	}
	if req.Password != "" {
		// The password only applies to a new account, which belongs to this tenant alone.
		if err := s.repo.CheckPassword(ctx, uuid.Nil, req.Password, c.Tenant); err != nil {
			return nil, kernel.IdentityErr(err)
		}
	}
	invitedBy := c.SelfPtr()
	var m *identity.Member
	var created bool
	// The membership and its entry are one change. A new person with no password could never sign in, so
	// that case refuses the whole change instead of undoing it.
	err = s.journal.ChangeNew(
		ctx,
		c,
		AuditEntity,
		audit.ActionCreate,
		func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
			var err error
			if m, created, err = s.repo.Add(ctx, identity.NewMember{
				TenantID:    c.Tenant,
				Email:       req.Email,
				Password:    req.Password,
				DisplayName: req.DisplayName,
				InvitedBy:   invitedBy,
			}); err != nil {
				return uuid.Nil, nil, kernel.IdentityErr(err)
			}
			if created && req.Password == "" {
				return uuid.Nil, nil, passwordRequired()
			}
			return m.ID, map[string][2]any{
				"email":       {nil, m.Email},
				"displayName": {nil, m.DisplayName},
				"roles":       {nil, roles},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	if len(roles) > 0 {
		if err := s.repo.Grant(ctx, c.Tenant, m.ID, roles, invitedBy); err != nil {
			// Undo the membership so a retry is not refused as "already a member".
			s.undoMember(ctx, c, m, reasonRolesFailed)
			return nil, err
		}
	}
	u, err := s.userOr(ctx, c.Tenant, m.ID)
	if err != nil {
		return nil, err
	}
	return &CreateUserResponse{
		User:            u,
		CreatedIdentity: created,
	}, nil
}

func (s *Service) Update(ctx context.Context, req *UpdateUserRequest) (*User, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	before, err := s.repo.Member(ctx, c.Tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			if err := s.repo.Rename(ctx, c.Tenant, id, req.DisplayName); err != nil {
				return nil, err
			}
			after, err := s.repo.Member(ctx, c.Tenant, id)
			if err != nil {
				return nil, err
			}
			if before.DisplayName == after.DisplayName {
				return nil, nil
			}
			return map[string][2]any{"displayName": {before.DisplayName, after.DisplayName}}, nil
		},
	)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return s.userOr(ctx, c.Tenant, id)
}

// wouldOrphanAdmins reports whether taking admin away from id (disable, remove, revoke) would leave
// the tenant with no active admin.
func (s *Service) wouldOrphanAdmins(ctx context.Context, tenant, id uuid.UUID) (bool, error) {
	admins, err := s.repo.WithRole(ctx, tenant, permission.RoleAdmin)
	if err != nil {
		return false, err
	}
	others, wasAdmin := otherAdmins(admins, id)
	if !wasAdmin {
		return false, nil
	}
	_, active, err := s.repo.Members(ctx, tenant, identity.ListQuery{
		IDs:    others,
		Status: identity.StatusActive,
		Limit:  1,
	})
	return active == 0, err
}

// guardTakingAway refuses an action on id that the caller may not take on themselves, or that would
// leave the tenant without an admin.
func (s *Service) guardTakingAway(
	ctx context.Context,
	c kernel.Caller,
	id uuid.UUID,
	what string,
) error {
	if id == c.Self {
		return selfModification(what)
	}
	orphan, err := s.wouldOrphanAdmins(ctx, c.Tenant, id)
	if err != nil {
		return err
	}
	if orphan {
		return lastAdmin()
	}
	return s.owners.Guard(ctx, c, id, what)
}

func (s *Service) setStatus(ctx context.Context, req *UserIdRequest, next string) (*User, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	before, err := s.repo.Member(ctx, c.Tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	if next == identity.StatusDisabled {
		if err := s.guardTakingAway(ctx, c, id, "disable"); err != nil {
			return nil, err
		}
	}
	if before.Status != next {
		err := s.journal.Change(
			ctx,
			c,
			AuditEntity,
			id,
			audit.ActionUpdate,
			func(ctx context.Context) (map[string][2]any, error) {
				return map[string][2]any{
						"status": {before.Status, next},
					}, s.repo.SetStatus(
						ctx,
						c.Tenant,
						id,
						next,
						s.journal.Now(),
					)
			},
		)
		if err != nil {
			return nil, kernel.IdentityErr(err)
		}
	}
	return s.userOr(ctx, c.Tenant, id)
}

func (s *Service) Disable(ctx context.Context, req *UserIdRequest) (*User, error) {
	return s.setStatus(ctx, req, identity.StatusDisabled)
}

func (s *Service) Enable(ctx context.Context, req *UserIdRequest) (*User, error) {
	return s.setStatus(ctx, req, identity.StatusActive)
}

func (s *Service) Remove(ctx context.Context, req *UserIdRequest) (*kernel.Empty, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	before, err := s.userOr(ctx, c.Tenant, id)
	if err != nil {
		return nil, err
	}
	if err := s.guardTakingAway(ctx, c, id, "remove"); err != nil {
		return nil, err
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionDelete,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{"email": {before.Email, nil}, "roles": {before.Roles, nil}},
				s.repo.Remove(ctx, c.Tenant, id, s.journal.Now())
		},
	)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	// The roles live in the tenant's own database, outside the change.
	if err := s.repo.RevokeAll(ctx, c.Tenant, id); err != nil {
		return nil, err
	}
	return &kernel.Empty{}, nil
}

func (s *Service) ResetPassword(
	ctx context.Context,
	req *ResetPasswordRequest,
) (*kernel.Empty, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	if err := s.owners.Guard(ctx, c, id, "reset the password of"); err != nil {
		return nil, err
	}
	m, err := s.repo.Member(ctx, c.Tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	if err := s.repo.CheckPassword(ctx, m.AccountID, req.Password, uuid.Nil); err != nil {
		return nil, kernel.IdentityErr(err)
	}
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{
					"password": {nil, "reset"},
				}, s.repo.SetPassword(
					ctx,
					m.AccountID,
					req.Password,
					s.journal.Now(),
				)
		},
	)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &kernel.Empty{}, nil
}

// ResetMfa turns off someone else's two-step sign-in. A person's own settings are internal/admin/mfa;
// this needs the owner guard of user administration.
func (s *Service) ResetMfa(ctx context.Context, req *UserIdRequest) (*kernel.Empty, error) {
	c, err := s.gate.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	if err := s.owners.Guard(ctx, c, id, "reset the MFA of"); err != nil {
		return nil, err
	}
	m, err := s.repo.Member(ctx, c.Tenant, id)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	// Taking away someone's second factor is the change an audit trail exists for: the entry and the
	// reset are one transaction, never a reset whose entry was lost.
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			return map[string][2]any{"mfa": {"on", "reset"}}, s.repo.DisableMFA(ctx, m.AccountID)
		},
	)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &kernel.Empty{}, nil
}

func (s *Service) ListAudit(
	ctx context.Context,
	req *ListUserAuditRequest,
) (*kernel.ListUserAuditResponse, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	return s.journal.ListAudit(ctx, c, AuditEntity, id, req.Cursor, req.Limit)
}
