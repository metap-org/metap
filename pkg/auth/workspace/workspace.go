// Package workspace creates the first account of a new workspace: the person becomes a member with the
// admin role and is the tenant's owner. It is one definition shared by self-service signup inside metap
// and by a tenancy service that provisions a tenant's own database, so the two cannot drift.
package workspace

import (
	"context"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// DB is what the steps need; a pool or a transaction on the tenant's database both satisfy it.
type DB interface {
	identity.DBTX
	rolestore.DBTX
}

// CreateFirstAdmin adds the person described by in to the tenant, makes sure the built-in roles exist, gives
// them the admin role and makes them the owner. Pass a transaction to make it all or nothing.
func CreateFirstAdmin(ctx context.Context, db DB, tenant uuid.UUID, in identity.NewMember) (*identity.Member, error) {
	in.TenantID = tenant
	m, _, err := identity.AddMember(ctx, db, in)
	if err != nil {
		return nil, err
	}
	if err := rolestore.EnsureBuiltinRoles(ctx, db, tenant); err != nil {
		return nil, err
	}
	if err := rolestore.AssignRole(ctx, db, tenant, m.ID, permission.RoleAdmin, nil); err != nil {
		return nil, err
	}
	if err := identity.SetOwner(ctx, db, tenant, m.ID); err != nil {
		return nil, err
	}
	return m, nil
}
