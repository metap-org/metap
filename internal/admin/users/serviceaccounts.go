// Service accounts: members that are not people.

package users

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

func (s *Service) CreateServiceAccount(
	ctx context.Context,
	req *CreateServiceAccountRequest,
) (*User, error) {
	c, err := s.deps.AdminDurable(ctx)
	if err != nil {
		return nil, err
	}
	roles := kernel.Dedupe(req.Roles)
	if err := s.checkRoles(ctx, c.Tenant, roles); err != nil {
		return nil, err
	}
	createdBy := c.SelfPtr()
	var m *identity.Member
	// The account and its entry are one change; the roles live in the tenant's own database, so they
	// are granted after it and the account is undone, in the trail too, if that fails.
	err = s.deps.ChangeNew(
		ctx,
		c,
		AuditEntity,
		audit.ActionCreate,
		func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
			var err error
			if m, err = s.store.CreateServiceAccount(
				ctx,
				c.Tenant,
				req.Name,
				createdBy,
			); err != nil {
				return uuid.Nil, nil, kernel.Err(
					http.StatusBadRequest,
					errcode.ValidationFailed,
					err.Error(),
				)
			}
			return m.ID, map[string][2]any{
				"serviceAccount": {nil, m.DisplayName},
				"roles":          {nil, roles},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	if len(roles) > 0 {
		if err := s.store.Grant(ctx, c.Tenant, m.ID, roles, createdBy); err != nil {
			s.undoMember(ctx, c, m, reasonRolesFailed)
			return nil, err
		}
	}
	return s.userOr(ctx, c.Tenant, m.ID)
}

func (s *Service) ListServiceAccounts(
	ctx context.Context,
	_ *kernel.Empty,
) (*ListUsersResponse, error) {
	c, err := s.deps.Admin(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := s.store.ServiceAccounts(ctx, c.Tenant)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	users, err := s.users(ctx, c.Tenant, ms)
	if err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return &ListUsersResponse{
		Users: users,
		Total: int32(len(users)),
	}, nil
}
