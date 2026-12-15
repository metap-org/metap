// Package support is roadmap 115 M10 as an administrative slice: time-boxed, reasoned, revocable
// vendor access. A tenant admin grants a role for a while (with a reason); a platform admin then
// starts a session under that grant, which is a service account in the tenant holding exactly the
// granted role plus a key that ends with the grant. types.go, rules.go (the wire form, the session's
// end, the error mapping), service.go (the repository interface: grants, the account, the key, the role in the tenant's
// own database) with its Postgres adapter, and this file, which only orchestrates.
package support

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// SupportRepository is where support grants live, and everything the slice needs from the rest of the system to
// start a session: the vendor person, a service account in the tenant holding the granted role, an
// API key, and the tenant's registry. Every error is pkg/auth/identity's or the tenant registry's,
// which kernel.TenantErr maps onto the platform envelope.
//
// Grants, accounts, keys and sessions live in the shared database; the role lives in the tenant's own
// (AssignRole, ClearRoles, KnownRoles), which a change on the shared database must not open itself
// (a second connection while the change holds the first), so the service does that work before or
// after the change.
type SupportRepository interface {
	CreateGrant(
		ctx context.Context,
		tenant, by uuid.UUID,
		reason, role string,
		hours int,
		now time.Time,
	) (*identity.SupportGrant, error)
	ListGrants(ctx context.Context, tenant uuid.UUID) ([]identity.SupportGrant, error)
	GetGrant(ctx context.Context, tenant, id uuid.UUID) (*identity.SupportGrant, error)
	// RevokeGrant ends a grant and removes its session members, returning them.
	RevokeGrant(ctx context.Context, tenant, id uuid.UUID, now time.Time) ([]uuid.UUID, error)
	// ExpireSessions removes the members of lapsed sessions and returns them.
	ExpireSessions(ctx context.Context, tenant uuid.UUID, now time.Time) ([]uuid.UUID, error)

	// In the tenant's own database:
	KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error)
	ClearRoles(ctx context.Context, tenant uuid.UUID, members []uuid.UUID) error
}

type Service struct {
	repo    SupportRepository
	gate    kernel.Gate
	journal kernel.Journal
}

// New is the service over store; deps carry the clock, the audit sink and the caller checks.
func New(repo SupportRepository, gate kernel.Gate, journal kernel.Journal) *Service {
	return &Service{
		repo:    repo,
		gate:    gate,
		journal: journal,
	}
}

// Grant lets platform support in for req.Hours with the given role, for a reason. A person grants
// it, not a service account.
func (s *Service) Grant(
	ctx context.Context,
	req *GrantSupportAccessRequest,
) (*SupportGrant, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	if c.Self == uuid.Nil {
		return nil, kernel.Err(
			http.StatusForbidden,
			errcode.Forbidden,
			"Support access is granted by a person, not a service account.",
		)
	}
	role := req.Role
	known, err := s.repo.KnownRoles(ctx, c.Tenant)
	if err != nil {
		return nil, err
	}
	if kernel.UnknownRoles(known, []string{role}) != nil || role == "" {
		return nil, kernel.Err(
			http.StatusBadRequest,
			errcode.ValidationFailed,
			"`role` must be a role of this tenant.",
		)
	}
	now := s.journal.Now()
	// The grant's id is made by the insert, and the audit entry names it, so both are made in the
	// change; the entry's record id is filled in once the grant exists.
	var g *identity.SupportGrant
	err = s.journal.ChangeNew(
		ctx,
		c,
		AuditEntity,
		audit.ActionCreate,
		func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
			var err error
			if g, err = s.repo.CreateGrant(
				ctx,
				c.Tenant,
				c.Self,
				req.Reason,
				role,
				int(req.Hours),
				now,
			); err != nil {
				return uuid.Nil, nil, mapErr(err)
			}
			return g.ID, map[string][2]any{
				"reason": {
					nil,
					g.Reason,
				},
				"role":      {nil, g.Role},
				"expiresAt": {nil, g.ExpiresAt.UTC().Format(time.RFC3339)},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	return view(*g, now), nil
}

// List is the tenant's grants and the sessions under them. Lapsed sessions are swept first, so none
// leaves a stale "Support" member behind.
func (s *Service) List(ctx context.Context) (*ListSupportGrantsResponse, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	now := s.journal.Now()
	if removed, err := s.repo.ExpireSessions(ctx, c.Tenant, now); err == nil {
		s.clearRoles(ctx, c.Tenant, removed)
	}
	grants, err := s.repo.ListGrants(ctx, c.Tenant)
	if err != nil {
		return nil, mapErr(err)
	}
	resp := &ListSupportGrantsResponse{Grants: []*SupportGrant{}}
	for _, g := range grants {
		resp.Grants = append(resp.Grants, view(g, now))
	}
	return resp, nil
}

// Revoke ends a grant at once: its keys stop working and its session members are removed.
func (s *Service) Revoke(ctx context.Context, req *SupportGrantIdRequest) (*SupportGrant, error) {
	c, err := s.gate.Admin(ctx)
	if err != nil {
		return nil, err
	}
	id, err := kernel.ParseID(req.Id)
	if err != nil {
		return nil, err
	}
	now := s.journal.Now()
	var members []uuid.UUID
	err = s.journal.Change(
		ctx,
		c,
		AuditEntity,
		id,
		audit.ActionUpdate,
		func(ctx context.Context) (map[string][2]any, error) {
			var err error
			if members, err = s.repo.RevokeGrant(ctx, c.Tenant, id, now); err != nil {
				return nil, mapErr(err)
			}
			return map[string][2]any{
				"revoked":       {false, true},
				"sessionsEnded": {nil, len(members)},
			}, nil
		},
	)
	if err != nil {
		return nil, err
	}
	// The roles live in the tenant's own database, outside the change (see SupportRepository).
	s.clearRoles(ctx, c.Tenant, members)
	g, err := s.repo.GetGrant(ctx, c.Tenant, id)
	if err != nil {
		return nil, mapErr(err)
	}
	return view(*g, now), nil
}

// clearRoles drops the roles of removed session members (best effort: the members are already
// deleted and their keys revoked, so they cannot act either way).
func (s *Service) clearRoles(ctx context.Context, tenant uuid.UUID, members []uuid.UUID) {
	if len(members) == 0 {
		return
	}
	_ = s.repo.ClearRoles(ctx, tenant, members)
}
