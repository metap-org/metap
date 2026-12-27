package signin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// errSSOEmailUnverified: the provider did not vouch for the address, so it may not be used to find,
// link or create a member.
var errSSOEmailUnverified = errors.New("the identity provider has not verified the email address")

// errSSODomainUnverified: the workspace has not proved it owns the address's domain, so the
// provider's say-so is not enough to find, link or create a member with that address.
var errSSODomainUnverified = errors.New("the workspace has not verified the email domain")

// FinishSSO turns an identity the connection verified into a session: domain restriction, member lookup
// or creation, role sync, then the session. No second factor follows: the identity provider is it.
func (s *Service) FinishSSO(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
	who *sso.VerifiedIdentity,
	c Client,
) (*Grant, error) {
	if !conn.EmailAllowed(who.Email) {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.SSOFailed,
			"This email address is not allowed to sign in to this workspace.",
			nil,
		)
	}
	member, err := s.ssoMember(ctx, tenant, conn, who)
	switch {
	case errors.Is(err, errSSOEmailUnverified):
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.SSOFailed,
			"The identity provider has not verified this email address, so it cannot be used to sign in.",
			nil,
		)
	case errors.Is(err, errSSODomainUnverified):
		return nil, serviceErr(http.StatusForbidden, errcode.SSOFailed,
			"This workspace has not verified that it owns the domain of your email address.", nil)
	case err != nil:
		return nil, IdentityError(err)
	}
	if member.Status != identity.StatusActive {
		return nil, serviceErr(
			http.StatusForbidden,
			errcode.AccountDisabled,
			"This account is disabled.",
			nil,
		)
	}
	if err := s.syncSSORoles(ctx, tenant, member, conn.Mapping(), who.Roles); err != nil {
		slog.ErrorContext(
			ctx,
			"sso: syncing roles from the identity provider",
			"tenant_id",
			tenant,
			"connection",
			conn.ID,
			"error",
			err,
		)
		return nil, serviceErr(
			http.StatusInternalServerError,
			errcode.SSOFailed,
			"Your roles could not be applied. Try again.",
			nil,
		)
	}
	return s.Issue(ctx, member.AccountID, identity.Membership{
		MemberID: member.ID,
		TenantID: tenant,
	}, c, identity.SignInSSO)
}

// syncSSORoles brings the roles the provider's claim decides (the mapping's values) in line with
// the claim, at every sign-in. Roles outside the map are left alone, and the owner keeps theirs:
// the provider cannot lock the person who is the way back in out of their own workspace.
func (s *Service) syncSSORoles(
	ctx context.Context,
	tenant uuid.UUID,
	member *identity.Member,
	mapping sso.RoleMapping,
	claimValues []string,
) error {
	managed := mapping.ManagedRoles()
	if mapping.Claim == "" || len(managed) == 0 {
		return nil
	}
	want := mapping.MappedRoles(claimValues)
	have, err := s.repo.RolesOf(ctx, tenant, member.ID)
	if err != nil {
		return err
	}
	held := map[string]bool{}
	for _, role := range have {
		held[role] = true
	}
	owner, err := s.repo.OwnerID(ctx, tenant)
	if err != nil {
		return err
	}
	for _, role := range managed {
		switch {
		case want[role] && !held[role]:
			if err := s.repo.AssignRole(ctx, tenant, member.ID, role); err != nil {
				return err
			}
		case !want[role] && held[role] && owner != member.ID:
			if err := s.repo.RevokeRole(ctx, tenant, member.ID, role); err != nil {
				return err
			}
		}
	}
	return nil
}

// ssoMember finds the member an IdP identity signs in as: the one already tied to this connection's
// subject, an existing member with that address (tied now), or a new one provisioned with the default
// role. The address counts only when the provider vouches for it and the connection proved its domain:
// another connection, even of this workspace, cannot speak for an address it does not own.
func (s *Service) ssoMember(
	ctx context.Context,
	tenant uuid.UUID,
	conn *sso.Connection,
	who *sso.VerifiedIdentity,
) (*identity.Member, error) {
	m, err := s.repo.FindLinkedMember(ctx, tenant, conn.ID, who.ExternalSubject)
	if err != nil || m != nil {
		return m, err
	}
	if !who.EmailVerified {
		return nil, errSSOEmailUnverified
	}
	if ok, err := s.repo.DomainVerifiedFor(ctx, conn.ID, who.Email); err != nil {
		return nil, err
	} else if !ok {
		return nil, errSSODomainUnverified
	}
	m, err = s.repo.MemberByEmail(ctx, tenant, who.Email)
	switch {
	case err == nil:
		if m.AuthProvider == identity.ServiceAccountProvider {
			return nil, errors.New("not a person")
		}
		if err := s.repo.LinkIdentity(ctx, m.ID, conn.ID, who.ExternalSubject); err != nil {
			return nil, err
		}
		return m, nil
	case !errors.Is(err, identity.ErrNotFound):
		return nil, err
	}
	return s.repo.AddExternalMember(ctx, tenant, ExternalMember{
		Email:       who.Email,
		Provider:    conn.Protocol,
		Connection:  conn.ID,
		Subject:     who.ExternalSubject,
		DefaultRole: conn.DefaultRole(),
	})
}
