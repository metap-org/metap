package users

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// PgUserRepository keeps people on the shared database and their roles in the tenant's own.
type PgUserRepository struct {
	dbs    kernel.Databases
	policy identity.PasswordPolicy
}

// PgUserRepository is checked against the interface at compile time.
var _ UserRepository = (*PgUserRepository)(nil)

// NewPgUserRepository is the store over the shared database; policy is each tenant's minimum password
// length (nil: the platform minimum).
func NewPgUserRepository(
	dbs kernel.Databases,
	policy identity.PasswordPolicy,
) *PgUserRepository {
	return &PgUserRepository{
		dbs:    dbs,
		policy: policy,
	}
}

func (s *PgUserRepository) InviterName(ctx context.Context, c kernel.Caller) string {
	return s.dbs.DisplayNameOf(ctx, c)
}

func (s *PgUserRepository) db() kernel.IdentityDB { return s.dbs.DB() }

func (s *PgUserRepository) Members(
	ctx context.Context,
	t uuid.UUID,
	q identity.ListQuery,
) ([]identity.Member, int, error) {
	return identity.ListMembers(ctx, s.db(), t, q)
}
func (s *PgUserRepository) Member(ctx context.Context, t, id uuid.UUID) (*identity.Member, error) {
	return identity.GetMember(ctx, s.db(), t, id)
}

func (s *PgUserRepository) MemberByEmail(
	ctx context.Context,
	t uuid.UUID,
	email string,
) (*identity.Member, error) {
	return identity.MemberByEmail(ctx, s.db(), t, email)
}

func (s *PgUserRepository) DomainScope(
	ctx context.Context,
	email string,
) (permission.ScopeRef, error) {
	conn, err := sso.DomainOwner(ctx, s.db(), email)
	if err != nil || conn == nil {
		return permission.ScopeRef{}, err
	}
	return permission.ScopeRef{
		Type: conn.ScopeType,
		ID:   conn.ScopeID,
	}, nil
}

func (s *PgUserRepository) Add(
	ctx context.Context,
	in identity.NewMember,
) (*identity.Member, bool, error) {
	return identity.AddMember(ctx, s.db(), in)
}
func (s *PgUserRepository) Rename(ctx context.Context, t, id uuid.UUID, name string) error {
	return identity.UpdateMember(ctx, s.db(), t, id, name)
}

func (s *PgUserRepository) SetStatus(
	ctx context.Context,
	t, id uuid.UUID,
	status string,
	now time.Time,
) error {
	return identity.SetMemberStatus(ctx, s.db(), t, id, status, now)
}
func (s *PgUserRepository) Remove(ctx context.Context, t, id uuid.UUID, now time.Time) error {
	return identity.RemoveMember(ctx, s.db(), t, id, now)
}

func (s *PgUserRepository) PendingInvitation(
	ctx context.Context,
	member uuid.UUID,
	now time.Time,
) (*identity.Invitation, error) {
	return identity.PendingInvitation(ctx, s.db(), member, now)
}

func (s *PgUserRepository) CheckInviteLimits(
	ctx context.Context,
	by *uuid.UUID,
	email string,
	now time.Time,
	limits identity.InviteLimits,
) error {
	return identity.CheckInviteLimits(ctx, s.db(), by, email, limits, now)
}

func (s *PgUserRepository) NewInvitation(
	ctx context.Context,
	t uuid.UUID,
	m *identity.Member,
	by *uuid.UUID,
	now time.Time,
	limits identity.InviteLimits,
) (token string, inv *identity.Invitation, newAccount bool, err error) {
	// The check and the invitation it allows are one transaction, so requests at once cannot pass it.
	err = pgx.BeginFunc(ctx, s.db(), func(tx pgx.Tx) error {
		if err := identity.CheckInviteLimits(ctx, tx, by, m.Email, limits, now); err != nil {
			return err
		}
		newAccount, err = identity.CanSetPasswordOnAccept(ctx, tx, m.AccountID, m.ID)
		if err != nil {
			return err
		}
		token, inv, err = identity.CreateInvitation(
			ctx,
			tx,
			identity.NewInvitation{
				TenantID:    t,
				MemberID:    m.ID,
				AccountID:   m.AccountID,
				NewIdentity: newAccount,
				InvitedBy:   by,
			},
			now,
		)
		return err
	})
	return token, inv, newAccount, err
}

func (s *PgUserRepository) CheckPassword(
	ctx context.Context,
	person uuid.UUID,
	password string,
	tenant uuid.UUID,
) error {
	if tenant == uuid.Nil {
		return identity.CheckPasswordPolicy(
			ctx,
			s.db(),
			person,
			password,
			s.policy,
		)
	}
	return identity.CheckPasswordPolicy(
		ctx,
		s.db(),
		person,
		password,
		s.policy,
		tenant,
	)
}

func (s *PgUserRepository) SetPassword(
	ctx context.Context,
	person uuid.UUID,
	pw string,
	now time.Time,
) error {
	return identity.SetPassword(ctx, s.db(), person, pw, now)
}
func (s *PgUserRepository) DisableMFA(ctx context.Context, person uuid.UUID) error {
	return identity.DisableMFA(ctx, s.db(), person)
}

func (s *PgUserRepository) CreateServiceAccount(
	ctx context.Context,
	t uuid.UUID,
	name string,
	by *uuid.UUID,
) (*identity.Member, error) {
	return identity.CreateServiceAccount(ctx, s.db(), t, name, by)
}

func (s *PgUserRepository) ServiceAccounts(
	ctx context.Context,
	t uuid.UUID,
) ([]identity.Member, error) {
	return identity.ListServiceAccounts(ctx, s.db(), t)
}

func (s *PgUserRepository) KnownRoles(ctx context.Context, t uuid.UUID) ([]string, error) {
	return s.dbs.KnownRoles(ctx, t)
}

func (s *PgUserRepository) RolesOf(
	ctx context.Context,
	t uuid.UUID,
	members []uuid.UUID,
) (roles map[uuid.UUID][]string, scoped map[uuid.UUID][]permission.ScopedRole, err error) {
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		var err error
		if roles, err = rolestore.RolesForUsers(ctx, db, t, members); err != nil {
			return err
		}
		scoped, err = rolestore.ScopedRolesForUsers(ctx, db, t, members)
		return err
	})
	return
}

func (s *PgUserRepository) WithRole(
	ctx context.Context,
	t uuid.UUID,
	role string,
) (ids []uuid.UUID, err error) {
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		var err error
		ids, err = rolestore.UsersWithRole(ctx, db, t, role)
		return err
	})
	return
}

func (s *PgUserRepository) Grant(
	ctx context.Context,
	t, member uuid.UUID,
	roles []string,
	by *uuid.UUID,
) error {
	return s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		for _, r := range roles {
			if err := rolestore.AssignRole(ctx, db, t, member, r, by); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *PgUserRepository) ChangeRole(
	ctx context.Context,
	t, member uuid.UUID,
	role string,
	assign bool,
	by *uuid.UUID,
) (roles []string, err error) {
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		var err error
		if assign {
			err = rolestore.AssignRole(ctx, db, t, member, role, by)
		} else {
			err = rolestore.RevokeRole(ctx, db, t, member, role)
		}
		if err != nil {
			return err
		}
		held, err := rolestore.RolesForUsers(ctx, db, t, []uuid.UUID{member})
		roles = held[member]
		return err
	})
	return
}

func (s *PgUserRepository) ChangeScopedRole(
	ctx context.Context,
	t uuid.UUID,
	member uuid.UUID,
	grant permission.ScopedRole,
	assign bool,
	by *uuid.UUID,
) (now []permission.ScopedRole, err error) {
	role, scopeType, scopeID := grant.Role, grant.ScopeType, grant.ScopeID
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		var err error
		if assign {
			err = rolestore.AssignScopedRole(ctx, db, t, member, permission.ScopedRole{
				Role:      role,
				ScopeType: scopeType,
				ScopeID:   scopeID,
			}, by)
		} else {
			err = rolestore.RevokeScopedRole(ctx, db, t, member, role, scopeType, scopeID)
		}
		if err != nil {
			return err
		}
		held, err := rolestore.ScopedRolesForUsers(ctx, db, t, []uuid.UUID{member})
		now = held[member]
		return err
	})
	return
}

func (s *PgUserRepository) RevokeAll(ctx context.Context, t, member uuid.UUID) error {
	return s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		return rolestore.RevokeAllRoles(ctx, db, t, member)
	})
}

func (s *PgUserRepository) ScopeMembers(
	ctx context.Context,
	t uuid.UUID,
	scopeType, scopeID string,
) (out []rolestore.ScopeMember, err error) {
	err = s.dbs.WithTenantTx(ctx, t, func(db rolestore.DBTX) error {
		var err error
		out, err = rolestore.MembersOfScope(ctx, db, t, scopeType, scopeID)
		return err
	})
	return
}
