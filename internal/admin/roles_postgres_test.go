//go:build integration

// Integration tests: role administration and the permissions a role grants.

package admin

import (
	"context"
	"net/http"
	"testing"

	"github.com/metap-org/metap/internal/admin/roles"
	"github.com/metap-org/metap/internal/admin/users"
	"github.com/metap-org/metap/pkg/permission/policypg"
	"github.com/metap-org/metap/pkg/permission/rolestore"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/permission"
)

func TestRoleAdminLifecycle(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	ctx := h.as(tenant, admin.ID)
	bg := context.Background()

	for _, bad := range []string{"Analyst", "1st", "has space", "__everyone__", ""} {
		assert.Equal(t, "validation_failed", errCode(t, func() error {
			_, err := h.client.Roles.Create(ctx, &roles.CreateRoleRequest{Name: bad})
			return err
		}), "name %q", bad)
	}

	created, err := h.client.Roles.Create(ctx, &roles.CreateRoleRequest{
		Name:        "analyst",
		Label:       "Analyst",
		Description: "Reads incidents",
	})
	require.NoError(t, err)
	assert.Equal(t, "Analyst", created.Label)
	assert.False(t, created.Builtin)
	assert.Equal(t, "role_exists", errCode(t, func() error {
		_, err := h.client.Roles.Create(ctx, &roles.CreateRoleRequest{Name: "analyst"})
		return err
	}))

	// An empty role is assignable at once: the catalog, not the policies, decides what exists.
	bob, err := h.client.Admin.Create(ctx, &users.CreateUserRequest{
		Email:    "bob@acme.io",
		Password: "bob-password",
		Roles:    []string{"analyst"},
	})
	require.NoError(t, err)

	list, err := h.client.Roles.List(ctx, &roles.ListRolesRequest{})
	require.NoError(t, err)
	byName := map[string]*roles.Role{}
	for _, r := range list.Roles {
		byName[r.Name] = r
	}
	require.Contains(t, byName, "admin", "the built-in role row exists without anyone creating it")
	assert.True(t, byName["admin"].Builtin)
	assert.EqualValues(t, 1, byName["analyst"].UserCount)
	assert.EqualValues(t, 0, byName["analyst"].PolicyCount)
	found, err := h.client.Roles.List(ctx, &roles.ListRolesRequest{Search: "incident"})
	require.NoError(t, err)
	require.Len(t, found.Roles, 1, "search matches the description")

	updated, err := h.client.Roles.Update(ctx, &roles.UpdateRoleRequest{
		Name:  "analyst",
		Label: "SOC analyst",
	})
	require.NoError(t, err)
	assert.Equal(t, "SOC analyst", updated.Label)
	assert.Empty(t, updated.Description, "update sets both fields")

	// Delete is refused while a member holds the role, then while a policy names it.
	_, err = h.client.Roles.Delete(ctx, &roles.RoleNameRequest{Name: "analyst"})
	require.Error(t, err)
	se := asServiceError(err)
	assert.Equal(t, "role_in_use", se.Code)
	assert.Equal(t, []string{"bob@acme.io"}, se.FieldErrors["members"])

	_, err = h.client.Admin.RevokeRole(ctx, &users.RoleRequest{
		Id:   bob.User.Id,
		Role: "analyst",
	})
	require.NoError(t, err)
	h.policyRole(tenant, "analyst")
	_, err = h.client.Roles.Delete(ctx, &roles.RoleNameRequest{Name: "analyst"})
	require.Error(t, err)
	se = asServiceError(err)
	assert.Equal(t, "role_in_use", se.Code)
	assert.Equal(t, []string{"test.things read"}, se.FieldErrors["policies"])
	assert.Empty(t, se.FieldErrors["members"])

	_, err = h.pool.Exec(bg, `DELETE FROM meta_policies`)
	require.NoError(t, err)
	_, err = h.client.Roles.Delete(ctx, &roles.RoleNameRequest{Name: "analyst"})
	require.NoError(t, err)
	assert.Equal(t, "not_found", errCode(t, func() error {
		_, err := h.client.Roles.Get(ctx, &roles.RoleNameRequest{Name: "analyst"})
		return err
	}))
	assert.Equal(t, "role_in_use", errCode(t, func() error {
		_, err := h.client.Roles.Delete(ctx, &roles.RoleNameRequest{Name: "admin"})
		return err
	}), "a built-in role is never deleted")

	// Recreated under the same name, the role starts a fresh audit trail (a new id).
	_, err = h.client.Roles.Create(ctx, &roles.CreateRoleRequest{Name: "analyst"})
	require.NoError(t, err)
	h.drainAudit()
	trail, err := h.client.Roles.ListAudit(ctx, &roles.ListRoleAuditRequest{Name: "analyst"})
	require.NoError(t, err)
	require.Len(t, trail.Events, 1)
	assert.Equal(t, "create", trail.Events[0].Action)

	// A role named only by a write outside the admin API (a policy, an assignment) joins the catalog.
	_, err = h.client.Admin.AssignRole(ctx, &users.RoleRequest{
		Id:   bob.User.Id,
		Role: "ghost",
	})
	assert.Error(t, err, "the admin API still refuses an unknown role")
	require.NoError(
		t,
		rolestore.AssignRole(bg, h.pool, tenant, uuid.MustParse(bob.User.Id), "auditor", nil),
	)
	_, err = h.client.Roles.Get(ctx, &roles.RoleNameRequest{Name: "auditor"})
	require.NoError(t, err)

	outsider := h.member(tenant, "viewer@acme.io")
	assert.Equal(t, http.StatusForbidden, statusOf(func() error {
		_, err := h.client.Roles.List(h.as(tenant, outsider.ID), &roles.ListRolesRequest{})
		return err
	}()))
}

func TestRolePermissionsReplaceBasicGrantsOnly(t *testing.T) {
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	ctx := h.as(tenant, admin.ID)
	bg := context.Background()

	_, err := h.client.Roles.Create(ctx, &roles.CreateRoleRequest{Name: "analyst"})
	require.NoError(t, err)
	// Not this call's to touch: an advanced row naming the role, and a basic row it shares.
	_, err = h.pool.Exec(bg, `INSERT INTO meta_policies (entity, action, roles, condition)
		VALUES ('waf.zones', 'delete', '["analyst"]', '{"field":"status","op":"eq","value":"paused"}')`)
	require.NoError(t, err)
	_, err = h.pool.Exec(bg, `INSERT INTO meta_policies (entity, action, roles)
		VALUES ('waf.rules', 'read', '["analyst","viewer"]')`)
	require.NoError(t, err)

	got, err := h.client.Roles.GetPermissions(ctx, &roles.RoleNameRequest{Name: "analyst"})
	require.NoError(t, err)
	require.Len(t, got.Grants, 1, "a shared basic row counts as the role's grant")
	require.Len(t, got.Advanced, 1)
	assert.Equal(t, "waf.zones", got.Advanced[0].Entity)
	assert.NotEmpty(t, string(got.Advanced[0].Condition))

	set, err := h.client.Roles.SetPermissions(ctx, &roles.SetRolePermissionsRequest{
		Role: "analyst",
		Grants: []*roles.RoleGrant{
			{Entity: "waf.zones", Action: "read"},
			{Entity: "waf.zones", Action: "update"},
			{Entity: "waf.zones", Action: "transition:pause"},
			{
				Entity: "waf.findings",
				Action: "transition:markFalsePositive",
			}, // 28 chars: needs migration 0042
			{
				Entity: "waf.zones",
				Action: "read",
			}, // duplicate, written once
		},
	})
	require.NoError(t, err)
	keys := []string{}
	for _, g := range set.Grants {
		keys = append(keys, g.Entity+" "+g.Action)
	}
	assert.ElementsMatch(t, []string{"waf.findings transition:markFalsePositive", "waf.zones read",
		"waf.zones transition:pause", "waf.zones update"}, keys)
	require.Len(t, set.Advanced, 1, "the advanced row survives")

	var shared []byte
	require.NoError(
		t,
		h.pool.QueryRow(bg, `SELECT roles FROM meta_policies WHERE entity = 'waf.rules'`).
			Scan(&shared),
	)
	assert.JSONEq(t, `["viewer"]`, string(shared), "the shared row loses only this role")

	// The saved grants are what the permission engine enforces, right away.
	perms := permission.NewPermissionService(policypg.NewPostgresPolicyStore(testRouterFor(h.pool)))
	rc := &permission.RequestContext{
		TenantID: tenant.String(),
		UserID:   uuid.NewString(),
		Roles:    []string{"analyst"},
		HasRoles: true,
	}
	allowed := func(d permission.PermissionDecision, err error) bool {
		require.NoError(t, err)
		return d.Allowed
	}
	assert.True(t, allowed(perms.CanUpdateEntity(bg, rc, "waf.zones")))
	assert.False(t, allowed(perms.CanCreateEntity(bg, rc, "waf.zones")))
	assert.True(t, allowed(perms.CanTransitionAction(bg, rc, "waf.zones", "pause")))
	assert.False(
		t,
		allowed(perms.CanTransitionAction(bg, rc, "waf.zones", "resume")),
		"only the granted workflow action",
	)
	assert.False(t, allowed(perms.CanReadEntity(bg, rc, "waf.rules")))

	assert.Equal(t, "validation_failed", errCode(t, func() error {
		_, err := h.client.Roles.SetPermissions(ctx, &roles.SetRolePermissionsRequest{
			Role:   "analyst",
			Grants: []*roles.RoleGrant{{Entity: "waf.zones", Action: "approve"}},
		})
		return err
	}), "an action outside the policy grammar")
	assert.Equal(t, "validation_failed", errCode(t, func() error {
		_, err := h.client.Roles.SetPermissions(
			ctx,
			&roles.SetRolePermissionsRequest{Role: "admin"},
		)
		return err
	}), "admin bypasses policies")
	assert.Equal(t, "not_found", errCode(t, func() error {
		_, err := h.client.Roles.SetPermissions(
			ctx,
			&roles.SetRolePermissionsRequest{Role: "ghost"},
		)
		return err
	}))

	// copyFrom starts a role with the source's basic grants (not its advanced rows).
	copied, err := h.client.Roles.Create(ctx, &roles.CreateRoleRequest{
		Name:     "analyst_two",
		CopyFrom: "analyst",
	})
	require.NoError(t, err)
	assert.EqualValues(t, 4, copied.PolicyCount)
	two, err := h.client.Roles.GetPermissions(ctx, &roles.RoleNameRequest{Name: "analyst_two"})
	require.NoError(t, err)
	assert.Len(t, two.Grants, 4)
	assert.Empty(t, two.Advanced)

	h.drainAudit()

	trail, err := h.client.Roles.ListAudit(ctx, &roles.ListRoleAuditRequest{Name: "analyst"})
	require.NoError(t, err)
	require.NotEmpty(t, trail.Events)
	assert.Contains(t, string(trail.Events[0].Diff), "granted")
	assert.Contains(t, string(trail.Events[0].Diff), "revoked")
}

// Roadmap 115 M6: a permission that belongs to no entity is declared once, granted to a role like
// any other, and enforced by CheckResource.
func TestVirtualResourceGrantsAreValidatedAndEnforced(t *testing.T) {
	permission.DeclareResource(permission.Resource{
		Name:        "test.requestdata",
		Description: "request data",
		Actions: []permission.ResourceAction{
			{
				Name:        "view",
				Description: "see request data",
			},
			{Name: "approve", Description: "approve a change request"},
		},
	})
	h := newIdentityHarness(t)
	tenant := uuid.New()
	admin := h.member(tenant, "admin@acme.io", "admin")
	bob := h.member(tenant, "bob@acme.io", "reviewer")
	h.policyRole(tenant, "reviewer")
	ctx := h.as(tenant, admin.ID)
	key := permission.ResourceKey("test.requestdata")

	list, err := h.client.Roles.ListResources(ctx, &Empty{})
	require.NoError(t, err)
	var found *roles.PermissionResource
	for _, r := range list.Resources {
		if r.Name == "test.requestdata" {
			found = r
		}
	}
	require.NotNil(t, found)
	assert.Equal(t, key, found.Key)
	assert.Len(t, found.Actions, 2)
	_, err = h.client.Roles.ListResources(h.as(tenant, bob.ID), &Empty{})
	assert.Equal(t, http.StatusForbidden, statusOf(err), "admins only")

	// Only declared actions of declared resources are grantable.
	for _, bad := range []*roles.RoleGrant{
		{Entity: key, Action: "read"}, // an entity action is not one of this resource's
		{Entity: key, Action: "nope"},
		{Entity: permission.ResourceKey("test.ghost"), Action: "view"},
	} {
		bad := bad
		assert.Equal(t, "validation_failed", errCode(t, func() error {
			_, err := h.client.Roles.SetPermissions(ctx, &roles.SetRolePermissionsRequest{
				Role:   "reviewer",
				Grants: []*roles.RoleGrant{bad},
			})
			return err
		}), "%+v", bad)
	}
	set, err := h.client.Roles.SetPermissions(ctx, &roles.SetRolePermissionsRequest{
		Role: "reviewer",
		Grants: []*roles.RoleGrant{
			{Entity: key, Action: "view"}, {Entity: "waf.zones", Action: "read"}},
	})
	require.NoError(t, err)
	assert.Len(t, set.Grants, 2)

	// The service honours it, for exactly the granted action.
	perms := permission.NewPermissionService(policypg.NewPostgresPolicyStore(testRouterFor(h.pool)))
	rc := &permission.RequestContext{
		TenantID: tenant.String(),
		UserID:   bob.ID.String(),
		Roles:    []string{"reviewer"},
		HasRoles: true,
	}
	d, err := perms.CheckResource(context.Background(), rc, "test.requestdata", "view")
	require.NoError(t, err)
	assert.True(t, d.Allowed)
	d, err = perms.CheckResource(context.Background(), rc, "test.requestdata", "approve")
	require.NoError(t, err)
	assert.False(t, d.Allowed)
}
