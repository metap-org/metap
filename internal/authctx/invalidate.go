package authctx

import (
	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
)

// SubscribeChanges makes a role or policy change made in this process show at once in the caches that
// hold a copy of it (the roles of a member, the tenant's policy matrix), instead of after their time to
// live. A change made by another process takes up to the time to live to arrive, unless a Relay runs.
// The returned function unsubscribes.
func SubscribeChanges(roles *RolesCache, policies permission.PolicyStore) func() {
	return rolestore.Subscribe(func(c rolestore.Change) { forget(roles, policies, c) })
}

func forget(roles *RolesCache, policies permission.PolicyStore, c rolestore.Change) {
	switch {
	case c.User != uuid.Nil:
		roles.Invalidate(c.Tenant, c.User)
	case !c.Policies:
		roles.InvalidateTenant(c.Tenant)
	}
	if matrix, ok := policies.(*permission.MatrixStore); ok && c.Policies {
		matrix.InvalidateTenant(c.Tenant)
	}
}

func forgetAll(roles *RolesCache, policies permission.PolicyStore) {
	roles.InvalidateAll()
	if matrix, ok := policies.(*permission.MatrixStore); ok {
		matrix.InvalidateAll()
	}
}
