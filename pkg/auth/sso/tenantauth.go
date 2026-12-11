// External identities (a person who signs in through an identity provider): looking one up and
// creating it on first sign-in. Plain library: no HTTP, no business-entity knowledge.
package sso

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/metap-org/metap/pkg/auth/identity"
)

// DBTX is satisfied by *pgxpool.Pool and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func authUserOf(m *identity.Member) *identity.AuthUser {
	if m == nil {
		return nil
	}
	return &identity.AuthUser{
		ID:       m.ID,
		TenantID: m.TenantID,
		Email:    m.Email,
	}
}

// FindExternalUser: a user JIT-provisioned (or previously linked) by a prior login through an
// external-identity provider ("oidc" or "oauth2") for this tenant — looked up by
// externalSubject (the IdP's stable subject identifier), never by email, since email can change
// at the IdP but the subject does not. Returns (nil, nil) when not found.
func FindExternalUser(
	ctx context.Context,
	db DBTX,
	tenantID uuid.UUID,
	provider, externalSubject string,
) (*identity.AuthUser, error) {
	m, err := identity.FindExternalMember(ctx, db, tenantID, provider, externalSubject)
	if err != nil {
		return nil, err
	}
	return authUserOf(m), nil
}

// JitProvisionExternalUser: first-ever login through an external-identity provider for this
// (tenantID, provider, externalSubject) — auto-creates the member (JIT provisioning, no admin
// pre-creation required), joining the identity that already has this email if there is one. No
// password is set, and no role is assigned: a JIT-provisioned user starts with zero roles, same
// deny-by-default posture PermissionService already applies to any roleless caller.
func JitProvisionExternalUser(
	ctx context.Context,
	db DBTX,
	tenantID uuid.UUID,
	provider, email, externalSubject string,
) (*identity.AuthUser, error) {
	m, _, err := identity.AddMember(ctx, db, identity.NewMember{
		TenantID:        tenantID,
		Email:           email,
		AuthProvider:    provider,
		ExternalSubject: externalSubject,
	})
	if err != nil {
		return nil, err
	}
	return authUserOf(m), nil
}
