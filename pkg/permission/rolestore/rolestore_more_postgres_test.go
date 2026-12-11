//go:build integration

package rolestore

import (
	"context"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
)

// A role scoped to one resource is kept apart from the tenant-wide roles, listed per scope and
// removed by user or by scope.
func TestScopedRolesLifecycle(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant, alice, bob := uuid.New(), uuid.New(), uuid.New()
	zoneA := permission.ScopedRole{
		Role:      "analyst",
		ScopeType: "zone",
		ScopeID:   "A",
	}

	require.NoError(t, AssignScopedRole(ctx, pool, tenant, alice, zoneA, nil))
	require.NoError(
		t,
		AssignScopedRole(ctx, pool, tenant, alice, zoneA, nil),
		"a duplicate is a no-op",
	)
	require.NoError(t, AssignScopedRole(ctx, pool, tenant, bob, permission.ScopedRole{
		Role:      "viewer",
		ScopeType: "zone",
		ScopeID:   "A",
	}, nil))
	require.NoError(t, AssignScopedRole(ctx, pool, tenant, alice, permission.ScopedRole{
		Role:      "viewer",
		ScopeType: "zone",
		ScopeID:   "B",
	}, nil))

	tenantWide, err := GetRolesForUser(ctx, pool, tenant, alice)
	require.NoError(t, err)
	assert.Empty(t, tenantWide, "a scoped role is not a tenant-wide role")

	scoped, err := ScopedRolesForUser(ctx, pool, tenant, alice)
	require.NoError(t, err)
	assert.ElementsMatch(t, []permission.ScopedRole{
		zoneA,
		{
			Role:      "viewer",
			ScopeType: "zone",
			ScopeID:   "B",
		},
	}, scoped)

	members, err := MembersOfScope(ctx, pool, tenant, "zone", "A")
	require.NoError(t, err)
	assert.ElementsMatch(t, []ScopeMember{
		{
			UserID: alice,
			Role:   "analyst",
		},
		{
			UserID: bob,
			Role:   "viewer",
		},
	}, members)

	require.NoError(t, RevokeScopedRole(ctx, pool, tenant, alice, "analyst", "zone", "nope"),
		"a revoke that matches nothing is a no-op")
	require.NoError(t, RevokeScopedRole(ctx, pool, tenant, alice, "analyst", "zone", "A"))
	scoped, err = ScopedRolesForUser(ctx, pool, tenant, alice)
	require.NoError(t, err)
	assert.Len(t, scoped, 1)

	require.NoError(t, RevokeScopedRolesOnScope(ctx, pool, tenant, "zone", "A"))
	members, err = MembersOfScope(ctx, pool, tenant, "zone", "A")
	require.NoError(t, err)
	assert.Empty(t, members, "removing the scope removes every assignment on it")

	require.NoError(t, RevokeScopedRolesOf(ctx, pool, tenant, alice))
	scoped, err = ScopedRolesForUser(ctx, pool, tenant, alice)
	require.NoError(t, err)
	assert.Empty(t, scoped, "a user who leaves keeps no scoped role")
}

func TestScopeValidation(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	for _, g := range []permission.ScopedRole{
		{
			Role:      "r",
			ScopeType: "Zone",
			ScopeID:   "a",
		},
		{
			Role:      "r",
			ScopeType: "1zone",
			ScopeID:   "a",
		},
		{
			Role:      "r",
			ScopeType: "zone",
			ScopeID:   "",
		},
	} {
		err := AssignScopedRole(ctx, pool, uuid.New(), uuid.New(), g, nil)
		assert.ErrorIs(t, err, ErrInvalidScope, g)
	}
	assert.NoError(t, ValidateScope("zone_set", "a"))
}

func TestTenantWideRolesForManyUsers(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant, a, b, c := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, AssignRole(ctx, pool, tenant, a, "sales", nil))
	require.NoError(t, AssignRole(ctx, pool, tenant, a, "support", nil))
	require.NoError(t, AssignRole(ctx, pool, tenant, b, "sales", nil))

	byUser, err := RolesForUsers(ctx, pool, tenant, []uuid.UUID{a, b, c})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"sales", "support"}, byUser[a])
	assert.Equal(t, []string{"sales"}, byUser[b])
	assert.Empty(t, byUser[c])

	holders, err := UsersWithRole(ctx, pool, tenant, "sales")
	require.NoError(t, err)
	assert.ElementsMatch(t, []uuid.UUID{a, b}, holders)

	require.NoError(t, RevokeAllRoles(ctx, pool, tenant, a))
	roles, err := GetRolesForUser(ctx, pool, tenant, a)
	require.NoError(t, err)
	assert.Empty(t, roles)
}

func TestRoleCatalog(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant := uuid.New()

	require.NoError(t, EnsureBuiltinRoles(ctx, pool, tenant))
	admin, err := GetRoleByName(ctx, pool, tenant, BuiltinRoleAdmin)
	require.NoError(t, err)
	assert.True(t, admin.Builtin)

	created, err := CreateRole(ctx, pool, tenant, "auditor", "Auditor", "reads the trail", nil)
	require.NoError(t, err)
	assert.False(t, created.Builtin)
	assert.Equal(t, "Auditor", created.Label)
	_, err = CreateRole(ctx, pool, tenant, "auditor", "", "", nil)
	assert.ErrorIs(t, err, ErrRoleExists)

	updated, err := UpdateRole(ctx, pool, tenant, "auditor", "Trail reader", "")
	require.NoError(t, err)
	assert.Equal(t, "Trail reader", updated.Label)
	assert.Empty(t, updated.Description)
	_, err = UpdateRole(ctx, pool, tenant, "ghost", "x", "")
	assert.ErrorIs(t, err, ErrRoleNotFound)

	found, err := ListRoleRows(ctx, pool, tenant, "trail")
	require.NoError(t, err)
	require.Len(t, found, 1, "search matches the label")
	assert.Equal(t, "auditor", found[0].Name)

	names, err := RoleNames(ctx, pool, tenant)
	require.NoError(t, err)
	sort.Strings(names)
	assert.Contains(t, names, "auditor")
	assert.Contains(t, names, BuiltinRoleAdmin)

	require.NoError(t, DeleteRole(ctx, pool, tenant, "auditor"))
	assert.ErrorIs(t, DeleteRole(ctx, pool, tenant, "auditor"), ErrRoleNotFound)
	_, err = GetRoleByName(ctx, pool, tenant, "auditor")
	assert.ErrorIs(t, err, ErrRoleNotFound)
}

// Caches of roles subscribe to changes; every write through the package tells them, and an
// unsubscribed listener hears nothing more.
func TestRoleChangesAreAnnounced(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	tenant, user := uuid.New(), uuid.New()
	var mu sync.Mutex
	var heard []Change
	stop := Subscribe(func(c Change) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, c)
	})

	require.NoError(t, AssignRole(ctx, pool, tenant, user, "sales", nil))
	require.NoError(t, AssignScopedRole(ctx, pool, tenant, user, permission.ScopedRole{
		Role:      "viewer",
		ScopeType: "zone",
		ScopeID:   "A",
	}, nil))
	require.NoError(t, RevokeRole(ctx, pool, tenant, user, "sales"))
	stop()
	require.NoError(t, AssignRole(ctx, pool, tenant, user, "support", nil))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, heard, 3)
	for _, c := range heard {
		assert.Equal(t, tenant, c.Tenant)
		assert.Equal(t, user, c.User)
	}
}
