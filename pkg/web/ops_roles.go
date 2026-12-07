// Admin operations: roles and their grants.

package web

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/admin/roles"
)

type listRolesIn struct {
	Search string `query:"search"`
}

type roleAuditIn struct {
	Name string `path:"name"`
	pageQuery
}

type grantsBody struct {
	Grants []*roles.RoleGrant `json:"grants"`
}

const rolePath = "/admin/roles/{name}"

func registerRoleOperations(api huma.API, state *State, s *roles.Service) {
	const tag = "Roles"
	name := func(v string) *roles.RoleNameRequest { return &roles.RoleNameRequest{Name: v} }

	adminOp(
		api,
		state,
		opOf("listRoles", http.MethodGet, "/admin/roles", "The tenant's roles", tag),
		func(ctx context.Context, in *listRolesIn) (*roles.ListRolesResponse, error) {
			return s.List(ctx, &roles.ListRolesRequest{Search: in.Search})
		},
	)
	create := opOf(
		"createRole",
		http.MethodPost,
		"/admin/roles",
		"Add a role (optionally copying another's permissions)",
		tag,
	)
	create.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		create,
		func(ctx context.Context, in *bodyIn[roles.CreateRoleRequest]) (*roles.Role, error) {
			return s.Create(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf("getRole", http.MethodGet, rolePath, "One role", tag),
		func(ctx context.Context, in *namePath) (*roles.Role, error) { return s.Get(ctx, name(in.Name)) },
	)
	adminOp(
		api,
		state,
		opOf(
			"updateRole",
			http.MethodPatch,
			rolePath,
			"Change a role's label or description",
			tag,
		),
		func(ctx context.Context, in *nameBodyIn[roles.UpdateRoleRequest]) (*roles.Role, error) {
			in.Body.Name = in.Name
			return s.Update(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf("deleteRole", http.MethodDelete, rolePath, "Delete a role", tag),
		func(ctx context.Context, in *namePath) (*admin.Empty, error) {
			return s.Delete(ctx, name(in.Name))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"getRolePermissions",
			http.MethodGet,
			"/admin/roles/{name}/permissions",
			"What a role may do",
			tag,
		),
		func(ctx context.Context, in *namePath) (*roles.RolePermissions, error) {
			return s.GetPermissions(ctx, name(in.Name))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"setRolePermissions",
			http.MethodPut,
			"/admin/roles/{name}/permissions",
			"Replace what a role may do",
			tag,
		),
		func(ctx context.Context, in *nameBodyIn[grantsBody]) (*roles.RolePermissions, error) {
			return s.SetPermissions(ctx, &roles.SetRolePermissionsRequest{
				Role:   in.Name,
				Grants: in.Body.Grants,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"listRoleAudit",
			http.MethodGet,
			"/admin/roles/{name}/audit",
			"Changes made to a role",
			tag,
		),
		func(ctx context.Context, in *roleAuditIn) (*admin.ListUserAuditResponse, error) {
			return s.ListAudit(ctx, &roles.ListRoleAuditRequest{
				Name:   in.Name,
				Cursor: in.Cursor,
				Limit:  in.Limit,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"listPermissionResources",
			http.MethodGet,
			"/admin/permission-resources",
			"Everything a role can be granted",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*roles.ListPermissionResourcesResponse, error) {
			return s.ListResources(ctx, &admin.Empty{})
		},
	)
}
