// Roles a user holds, tenant-wide and inside one scope, and who is in a scope.

package users

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

func (s *Service) changeRole(ctx context.Context, req *RoleRequest, assign bool) (*User, error) {
	c, err := s.gate.Admin(ctx)
	if err == nil && assign {
		c, err = s.gate.AdminDurable(ctx)
	}
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	role := strings.TrimSpace(req.Role)
	before, err := s.userOr(ctx, c.Tenant, id)
	if err != nil {
		return nil, err
	}
	if req.ScopeType != "" || req.ScopeId != "" {
		return s.changeScopedRole(ctx, c, id, permission.ScopedRole{
			Role:      role,
			ScopeType: req.ScopeType,
			ScopeID:   req.ScopeId,
		}, assign, before)
	}
	if assign {
		if err := s.checkRoles(ctx, c.Tenant, []string{role}); err != nil {
			return nil, err
		}
	} else if role == permission.RoleAdmin {
		if err := s.guardTakingAway(ctx, c, id, "remove the admin role from"); err != nil {
			return nil, err
		}
	}
	// The role and its entry are one change on the tenant's own database, where user_roles live.
	err = s.journal.ChangeInTenant(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			roles, err := s.repo.ChangeRole(ctx, c.Tenant, id, role, assign, c.SelfPtr())
			if err != nil {
				return nil, err
			}
			if roles == nil {
				roles = []string{}
			}
			if slices.Equal(before.Roles, roles) {
				return nil, nil
			}
			return map[string][2]any{"roles": {before.Roles, roles}}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.userOr(ctx, c.Tenant, id)
}

// changeScopedRole assigns or revokes a role only on one scope (roadmap 115 M1). There is no last-admin
// guard here: a role held on a scope is never the tenant's admin.
func (s *Service) changeScopedRole(
	ctx context.Context,
	c kernel.Caller,
	id uuid.UUID,
	grant permission.ScopedRole,
	assign bool,
	before *User,
) (*User, error) {
	role, scopeType, scopeID := grant.Role, grant.ScopeType, grant.ScopeID
	if err := rolestore.ValidateScope(scopeType, scopeID); err != nil {
		return nil, scopeInvalid(err)
	}
	if assign {
		if err := s.checkRoles(ctx, c.Tenant, []string{role}); err != nil {
			return nil, err
		}
	}
	err := s.journal.ChangeInTenant(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			held, err := s.repo.ChangeScopedRole(
				ctx,
				c.Tenant,
				id,
				permission.ScopedRole{
					Role:      role,
					ScopeType: scopeType,
					ScopeID:   scopeID,
				},
				assign,
				c.SelfPtr(),
			)
			if err != nil {
				return nil, err
			}
			now := scopedView(held)
			if sameScoped(before.ScopedRoles, now) {
				return nil, nil
			}
			return map[string][2]any{
				"scopedRoles": {scopedForAudit(before.ScopedRoles), scopedForAudit(now)},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return s.userOr(ctx, c.Tenant, id)
}

func (s *Service) AssignRole(ctx context.Context, req *RoleRequest) (*User, error) {
	return s.changeRole(ctx, req, true)
}

func (s *Service) RevokeRole(ctx context.Context, req *RoleRequest) (*User, error) {
	return s.changeRole(ctx, req, false)
}

// ListScopeMembers answers "who can see this zone": every user holding a role on the scope.
func (s *Service) ListScopeMembers(
	ctx context.Context,
	req *ScopeRequest,
) (*ListScopeMembersResponse, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	if err := rolestore.ValidateScope(req.ScopeType, req.ScopeId); err != nil {
		return nil, kernel.Err(http.StatusBadRequest, errcode.ValidationFailed, err.Error())
	}
	members, err := s.repo.ScopeMembers(ctx, c.Tenant, req.ScopeType, req.ScopeId)
	if err != nil {
		return nil, err
	}
	resp := &ListScopeMembersResponse{Members: []*ScopeMember{}}
	for _, m := range members {
		mem, err := s.repo.Member(ctx, c.Tenant, m.UserID)
		if err != nil {
			continue // removed since: the assignment is stale and shows no one
		}
		resp.Members = append(resp.Members, &ScopeMember{
			UserId:      m.UserID.String(),
			Email:       mem.Email,
			DisplayName: mem.DisplayName,
			Role:        m.Role,
		})
	}
	return resp, nil
}
