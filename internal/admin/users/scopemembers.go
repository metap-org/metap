// Who holds a role inside one scope, managed by that scope's admins (roadmap 134).

package users

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// ListScopeMembers answers "who can see this zone": every user holding a role on the scope.
func (s *Service) ListScopeMembers(
	ctx context.Context,
	req *ScopeRequest,
) (*ListScopeMembersResponse, error) {
	c, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkScope(ctx, c, req.ScopeType, req.ScopeId); err != nil {
		return nil, err
	}
	members, err := s.repo.ScopeMembers(ctx, c.Tenant, req.ScopeType, req.ScopeId)
	if err != nil {
		return nil, err
	}
	known, err := s.repo.KnownRoles(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	resp := &ListScopeMembersResponse{
		Members:        []*ScopeMember{},
		GrantableRoles: grantable(known),
	}
	for _, m := range members {
		mem, err := s.repo.Member(ctx, c.Tenant, m.UserID)
		if errors.Is(err, identity.ErrNotFound) {
			continue // removed since: the assignment is stale and shows no one
		}
		if err != nil {
			return nil, err
		}
		resp.Members = append(resp.Members, scopeMember(mem, m.Role))
	}
	return resp, nil
}

// AddScopeMember gives a person a role inside one scope, by their address: an admin of a scope cannot
// list the tenant's people. Someone new is invited, and someone still invited gets a fresh link.
func (s *Service) AddScopeMember(
	ctx context.Context,
	req *AddScopeMemberRequest,
) (*AddScopeMemberResponse, error) {
	c, err := s.gate.ScopeAdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkScope(ctx, c, req.ScopeType, req.ScopeId); err != nil {
		return nil, err
	}
	grant := permission.ScopedRole{
		Role:      strings.TrimSpace(req.Role),
		ScopeType: req.ScopeType,
		ScopeID:   req.ScopeId,
	}
	known, err := s.repo.KnownRoles(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	if err := kernel.UnknownRoles(grantable(known), []string{grant.Role}); err != nil {
		return nil, err
	}
	email, err := identity.NormalizeEmail(req.Email)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	if err := s.checkAddress(ctx, c, email); err != nil {
		return nil, err
	}
	m, err := s.repo.MemberByEmail(ctx, c.Tenant, email)
	isNew := errors.Is(err, identity.ErrNotFound)
	if isNew || (err == nil && m.Status == identity.StatusInvited) {
		// Before anything is written. The invitation itself is judged again when it is made.
		if err := s.repo.CheckInviteLimits(
			ctx, c.SelfPtr(), email, s.journal.Now(), s.limitsOf(c),
		); err != nil {
			return nil, kernel.IdentityErr(err)
		}
	}
	if isNew {
		m, err = s.addInvited(ctx, c, email, req.DisplayName, []string{})
	}
	if err != nil {
		return nil, err
	}
	if !canJoinScope(m) {
		return nil, kernel.Err(
			kernel.StatusConflict,
			errcode.MemberNotAddable,
			"This person cannot be added. Ask a workspace admin.",
		)
	}
	resp, err := s.joinScope(ctx, c, m, grant)
	if err != nil && isNew {
		s.undoMember(ctx, c, m, "the role or the invitation failed")
		return nil, errors.Join(err, s.repo.RevokeAll(ctx, c.Tenant, m.ID))
	}
	return resp, err
}

// joinScope gives m the role and, while they have yet to join, a link.
func (s *Service) joinScope(
	ctx context.Context,
	c kernel.Caller,
	m *identity.Member,
	grant permission.ScopedRole,
) (*AddScopeMemberResponse, error) {
	before, err := s.userOr(ctx, c.Tenant, m.ID)
	if err != nil {
		return nil, err
	}
	if _, err := s.changeScopedRole(ctx, c, m.ID, grant, true, before); err != nil {
		return nil, err
	}
	resp := &AddScopeMemberResponse{Member: scopeMember(m, grant.Role)}
	if m.Status != identity.StatusInvited {
		return resp, nil
	}
	invitation, err := s.issueInvitation(ctx, c, m.ID)
	if err != nil {
		return nil, err
	}
	resp.EmailSent = invitation.EmailSent
	// The link proves the address is the reader's own. An admin of a scope could otherwise take any
	// address that has no account yet, and wait for another scope to give it a role.
	if c.RC.IsAdmin() {
		resp.AcceptUrl = invitation.AcceptUrl
	}
	return resp, nil
}

// RemoveScopeMember takes a role inside one scope away. The person keeps their account and whatever
// they hold elsewhere.
func (s *Service) RemoveScopeMember(
	ctx context.Context,
	req *RemoveScopeMemberRequest,
) (*kernel.Empty, error) {
	c, err := s.gate.ScopeAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkScope(ctx, c, req.ScopeType, req.ScopeId); err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.UserId)
	if err != nil {
		return nil, err
	}
	// An admin of the scope always remains: the one asking.
	if req.Role == permission.RoleAdmin && id == c.Self && !c.RC.IsAdmin() {
		return nil, selfModification("remove the admin role from")
	}
	before, err := s.userOr(ctx, c.Tenant, id)
	if err != nil {
		return nil, err
	}
	_, err = s.changeScopedRole(ctx, c, id, permission.ScopedRole{
		Role:      req.Role,
		ScopeType: req.ScopeType,
		ScopeID:   req.ScopeId,
	}, false, before)
	if err != nil {
		return nil, err
	}
	return &kernel.Empty{}, nil
}

func (s *Service) checkScope(
	ctx context.Context,
	c kernel.Caller,
	scopeType, scopeID string,
) error {
	if err := rolestore.ValidateScope(scopeType, scopeID); err != nil {
		return scopeInvalid(err)
	}
	return s.gate.AdminOf(ctx, c, permission.ScopeRef{
		Type: scopeType,
		ID:   scopeID,
	})
}

// checkAddress keeps an admin of one scope from adding people whose domain another scope has proved: a
// role elsewhere stops that scope's single sign-on from taking them in the first time.
func (s *Service) checkAddress(ctx context.Context, c kernel.Caller, email string) error {
	owner, err := s.repo.DomainScope(ctx, email)
	if err != nil {
		return err
	}
	if owner.Type == "" || access.AdminOfScope(c.RC, owner.Type, owner.ID) {
		return nil
	}
	return kernel.Err(
		kernel.StatusConflict,
		errcode.MemberNotAddable,
		"This address belongs to another organization. Ask a workspace admin.",
	)
}

// grantable is the roles that mean something inside a scope. Pure.
func grantable(known []string) []string {
	return slices.DeleteFunc(slices.Clone(known), func(role string) bool {
		return role == access.RolePlatformAdmin
	})
}

// canJoinScope says whether m is a person who can sign in, now or once they accept. Pure.
func canJoinScope(m *identity.Member) bool {
	return m.Status != identity.StatusDisabled &&
		m.AuthProvider != identity.ServiceAccountProvider &&
		m.AuthProvider != identity.ServicePrincipalProvider
}

// scopeMember is m holding role, as the API shows it. Pure.
func scopeMember(m *identity.Member, role string) *ScopeMember {
	return &ScopeMember{
		UserId:      m.ID.String(),
		Email:       m.Email,
		DisplayName: m.DisplayName,
		Role:        role,
		Status:      m.Status,
	}
}
