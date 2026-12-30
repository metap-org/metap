// Package account is the signed-in person's own view (roadmap 113): who they are, their display name,
// the tenants they belong to and the people they can pick in their own tenant. Any signed-in subject
// may call it; nothing here administers anyone else. types.go, the repository interface with its Postgres adapter, and
// this file. (Their two-step settings are internal/admin/mfa and their sessions internal/admin/sessions.)
package account

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
)

// AccountRepository is what a signed-in person can see and change about themselves, and who shares their tenant.
type AccountRepository interface {
	Member(ctx context.Context, tenant, id uuid.UUID) (*identity.Member, error)
	Rename(ctx context.Context, tenant, id uuid.UUID, displayName string) error
	// AccountOf is the person behind a member (identity.ErrNotFound: none).
	AccountOf(ctx context.Context, tenant, member uuid.UUID) (uuid.UUID, error)
	// Memberships is every tenant the person belongs to.
	Memberships(ctx context.Context, person uuid.UUID) ([]identity.Membership, error)
	Members(
		ctx context.Context,
		tenant uuid.UUID,
		q identity.ListQuery,
	) ([]identity.Member, int, error)
	// OnScopes is the members who hold a role on any of the scopes.
	OnScopes(
		ctx context.Context,
		tenant uuid.UUID,
		scopes []permission.ScopeRef,
	) ([]uuid.UUID, error)
}

type Service struct {
	repo         AccountRepository
	peopleScopes kernel.PeopleScopesFunc
}

func New(repo AccountRepository) *Service {
	return &Service{
		repo: repo,
	}
}

// WithPeopleScopes limits whom a caller with no tenant-wide role sees listed; nil limits nobody.
func (s *Service) WithPeopleScopes(scopes kernel.PeopleScopesFunc) *Service {
	s.peopleScopes = scopes
	return s
}

func (s *Service) me(ctx context.Context, c kernel.Caller) (*Me, error) {
	me := &Me{
		UserId:   c.RC.UserID,
		TenantId: c.RC.TenantID,
		Roles:    c.RC.Roles,
	}
	if me.Roles == nil {
		me.Roles = []string{}
	}
	m, err := s.repo.Member(ctx, c.Tenant, c.Self)
	if err == nil {
		me.Email, me.DisplayName = m.Email, m.DisplayName
	} else if !errors.Is(err, identity.ErrNotFound) {
		return nil, err
	}
	return me, nil
}

func (s *Service) Get(ctx context.Context, _ *kernel.Empty) (*Me, error) {
	c, err := kernel.Authenticated(ctx)
	if err != nil {
		return nil, err
	}
	return s.me(ctx, c)
}

func (s *Service) UpdateProfile(ctx context.Context, req *UpdateProfileRequest) (*Me, error) {
	c, err := kernel.Authenticated(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.repo.Rename(ctx, c.Tenant, c.Self, req.DisplayName); err != nil {
		return nil, kernel.IdentityErr(err)
	}
	return s.me(ctx, c)
}

// ListTenantUsers is the active members of the caller's tenant (for pickers), up to req.Limit; only
// those the caller may see (visible).
func (s *Service) ListTenantUsers(
	ctx context.Context,
	req *ListTenantUsersRequest,
) (*ListTenantUsersResponse, error) {
	c, err := kernel.Authenticated(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := s.visible(ctx, c)
	if err != nil {
		return nil, err
	}
	out := &ListTenantUsersResponse{Users: []*TenantUser{}}
	want := int(req.Limit)
	for offset := 0; ; offset += identity.MaxListLimit {
		page, total, err := s.repo.Members(ctx, c.Tenant, identity.ListQuery{
			Search: req.Search,
			Status: identity.StatusActive,
			IDs:    ids,
			Offset: offset,
			Limit:  identity.MaxListLimit,
		})
		if err != nil {
			return nil, err
		}
		for _, m := range page {
			if want > 0 && len(out.Users) == want {
				return out, nil
			}
			out.Users = append(out.Users, &TenantUser{
				Id:          m.ID.String(),
				Email:       m.Email,
				DisplayName: m.DisplayName,
			})
		}
		if len(page) == 0 || offset+len(page) >= total {
			return out, nil
		}
	}
}

// visible is the members the caller may see listed, nil for all of them. Someone with a tenant-wide
// role works across the tenant and sees everyone; anyone else sees themselves and the people in the
// scopes the product names, so one customer's people are not shown to another's.
func (s *Service) visible(ctx context.Context, c kernel.Caller) ([]uuid.UUID, error) {
	if s.peopleScopes == nil || len(c.RC.Roles) > 0 {
		return nil, nil
	}
	ids := []uuid.UUID{c.Self}
	if len(c.RC.ScopedRoles) == 0 {
		return ids, nil
	}
	scopes, err := s.peopleScopes(ctx, c.RC)
	if err != nil || len(scopes) == 0 {
		return ids, err
	}
	others, err := s.repo.OnScopes(ctx, c.Tenant, scopes)
	return append(ids, others...), err
}
