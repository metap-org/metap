package access

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
)

func caller(tenant uuid.UUID, roles ...string) *permission.RequestContext {
	return &permission.RequestContext{
		TenantID: tenant.String(),
		UserID:   uuid.NewString(),
		Roles:    roles,
		HasRoles: true,
	}
}

func TestEverySignedInCallerMayUseAnAuthenticatedOperation(t *testing.T) {
	require.Empty(t, Refusal(Authenticated, caller(uuid.New())))
	require.Empty(t, Refusal(Authenticated, caller(uuid.New(), "viewer")))
}

func TestAnAdminOperationNeedsTheAdminRole(t *testing.T) {
	tenant := uuid.New()
	require.Contains(t, Refusal(Admin, caller(tenant, "viewer")), "admin role")
	require.Contains(t, Refusal(Admin, caller(tenant)), "admin role")
	require.Empty(t, Refusal(Admin, caller(tenant, "admin")))
	require.Empty(t, Refusal(Admin, caller(tenant, "viewer", "admin")))
}

func TestADurableOperationNeedsAnAdminToo(t *testing.T) {
	tenant := uuid.New()
	require.NotEmpty(t, Refusal(Durable, caller(tenant, "viewer")))
	require.Empty(
		t,
		Refusal(Durable, caller(tenant, "admin")),
		"the support-session half is the database's to check",
	)
}

func TestAScopedTokenNeedsTheAdminScopeEvenForAnAdmin(t *testing.T) {
	rc := caller(uuid.New(), "admin")
	rc.ApplyOAuthGrant("read:waf.zones", "client-1", true)
	require.Contains(t, Refusal(Admin, rc), "OAuth2 scope")
	rc.ApplyOAuthGrant("admin", "client-1", true)
	require.Empty(t, Refusal(Admin, rc))
}

// No level lets the platform's own role stand in for a tenant admin, in the nil tenant or any other: the
// role is checked by the tenancy service on its own actions, never by a route here.
func TestThePlatformRoleIsNotAnAdminAnywhere(t *testing.T) {
	for _, tenant := range []uuid.UUID{uuid.Nil, uuid.New()} {
		for _, level := range []Level{Admin, Durable} {
			require.Contains(
				t,
				Refusal(level, caller(tenant, RolePlatformAdmin)),
				"admin role",
				"%v in %s",
				level,
				tenant,
			)
		}
		require.Empty(t, Refusal(Authenticated, caller(tenant, RolePlatformAdmin)))
	}
}

func TestLevelsHaveNames(t *testing.T) {
	require.Equal(t, "admin", Admin.String())
	require.Equal(t, "durable", Durable.String())
}
