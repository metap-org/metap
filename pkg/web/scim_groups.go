package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/metap-org/metap/internal/admin/roles"
	"github.com/metap-org/metap/internal/admin/users"
	"github.com/metap-org/metap/internal/scim"
)

// SCIM Groups are the tenant's roles (internal/scim/groups.go): the id is the role's id, members are
// the members holding the role tenant-wide. Membership changes go through users.Service, so the
// last-admin guard, the owner's protection and the audit entries are the admin API's own. A change
// of several members is applied one member at a time (each is its own audited change), so a failure
// midway leaves the members before it changed; a provider retries the PATCH, which is idempotent.

const groupPage = 200

// role finds a role by its id.
func (h *scimHandler) role(ctx context.Context, id string) (*roles.Role, error) {
	res, err := h.roles.List(ctx, &roles.ListRolesRequest{})
	if err != nil {
		return nil, err
	}
	for _, r := range res.Roles {
		if r.Id == id {
			return r, nil
		}
	}
	return nil, &scim.Problem{
		Status: http.StatusNotFound,
		Detail: "No group with this id.",
	}
}

// holders is every member holding the role tenant-wide.
func (h *scimHandler) holders(ctx context.Context, name string) ([]*users.User, error) {
	var out []*users.User
	req := &users.ListUsersRequest{
		Role:  name,
		Limit: groupPage,
	}
	for {
		res, err := h.users.List(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, u := range res.Users {
			if hasRole(u, name) {
				out = append(out, u)
			}
		}
		req.Offset += int32(len(res.Users))
		if len(res.Users) == 0 || req.Offset >= res.Total {
			return out, nil
		}
	}
}

func hasRole(u *users.User, name string) bool {
	for _, r := range u.Roles {
		if r == name {
			return true
		}
	}
	return false
}

func (h *scimHandler) group(ctx context.Context, r *roles.Role) (map[string]any, []string, error) {
	held, err := h.holders(ctx, r.Name)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, 0, len(held))
	for _, u := range held {
		ids = append(ids, u.Id)
	}
	return scim.GroupResource(r, scim.MembersOf(held)), ids, nil
}

func (h *scimHandler) listGroups(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	page, prob := scim.PageOf(q.Get("count"), q.Get("startIndex"))
	if prob != nil {
		scimProblem(w, prob)
		return
	}
	only := ""
	if f := q.Get("filter"); f != "" {
		name, ok := scim.GroupNameFilter(f)
		if !ok {
			scimProblem(w, scim.GroupFilterProblem())
			return
		}
		only = name
	}
	res, err := h.roles.List(ctx, &roles.ListRolesRequest{})
	if err != nil {
		scimFromErr(w, err)
		return
	}
	var matching []*roles.Role
	for _, role := range res.Roles {
		if only == "" || role.Name == only {
			matching = append(matching, role)
		}
	}
	from := min(int(page.Offset), len(matching))
	to := min(from+int(page.Limit), len(matching))
	resources := []map[string]any{}
	for _, role := range matching[from:to] {
		resource, _, err := h.group(ctx, role)
		if err != nil {
			scimFromErr(w, err)
			return
		}
		resources = append(resources, resource)
	}
	scimWrite(
		w,
		http.StatusOK,
		map[string]any{"schemas": []string{scim.ListSchema}, "totalResults": len(matching),
			"startIndex": page.Start, "itemsPerPage": len(resources), "Resources": resources},
	)
}

func (h *scimHandler) getGroup(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	role, err := h.role(ctx, r.PathValue("id"))
	if err != nil {
		scimFromErr(w, err)
		return
	}
	resource, _, err := h.group(ctx, role)
	if err != nil {
		scimFromErr(w, err)
		return
	}
	scimWrite(w, http.StatusOK, resource)
}

// setMembers changes who holds the role: assigns to add, revokes from remove.
func (h *scimHandler) setMembers(ctx context.Context, name string, add, remove []string) error {
	for _, id := range add {
		if _, err := h.users.AssignRole(ctx, &users.RoleRequest{Id: id, Role: name}); err != nil {
			return err
		}
	}
	for _, id := range remove {
		if _, err := h.users.RevokeRole(ctx, &users.RoleRequest{Id: id, Role: name}); err != nil {
			return err
		}
	}
	return nil
}

func (h *scimHandler) createGroup(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	var body scim.GroupBody
	if !h.decode(w, r, &body) {
		return
	}
	name := strings.TrimSpace(body.DisplayName)
	if name == "" {
		scimFail(w, http.StatusBadRequest, "invalidValue", "`displayName` is required.")
		return
	}
	role, err := h.roles.Create(ctx, &roles.CreateRoleRequest{Name: name, Label: name})
	if err != nil {
		scimFromErr(w, err)
		return
	}
	if err := h.setMembers(ctx, role.Name, body.MemberIDs(), nil); err != nil {
		scimFromErr(w, err)
		return
	}
	resource, _, err := h.group(ctx, role)
	if err != nil {
		scimFromErr(w, err)
		return
	}
	w.Header().Set("Location", "/scim/v2/Groups/"+role.Id)
	scimWrite(w, http.StatusCreated, resource)
}

func (h *scimHandler) replaceGroup(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	var body scim.GroupBody
	if !h.decode(w, r, &body) {
		return
	}
	role, err := h.role(ctx, r.PathValue("id"))
	if err != nil {
		scimFromErr(w, err)
		return
	}
	if body.DisplayName != "" && body.DisplayName != role.Name {
		scimProblem(w, scim.GroupNameChanged())
		return
	}
	h.finish(w, ctx, role, func(current []string) ([]string, []string) {
		return scim.Diff(current, body.MemberIDs())
	})
}

func (h *scimHandler) patchGroup(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	var body struct {
		Operations []scim.PatchOp `json:"Operations"`
	}
	if !h.decode(w, r, &body) {
		return
	}
	patch, prob := scim.ParseGroupPatch(body.Operations)
	if prob != nil {
		scimProblem(w, prob)
		return
	}
	role, err := h.role(ctx, r.PathValue("id"))
	if err != nil {
		scimFromErr(w, err)
		return
	}
	if !patch.SameName(role.Name) {
		scimProblem(w, scim.GroupNameChanged())
		return
	}
	h.finish(w, ctx, role, patch.Target)
}

// finish applies the change that turns the group's current members into the wanted ones and answers
// with the group as it is then.
func (h *scimHandler) finish(
	w http.ResponseWriter,
	ctx context.Context,
	role *roles.Role,
	change func(current []string) (add, remove []string),
) {
	_, current, err := h.group(ctx, role)
	if err != nil {
		scimFromErr(w, err)
		return
	}
	add, remove := change(current)
	if err := h.setMembers(ctx, role.Name, add, remove); err != nil {
		scimFromErr(w, err)
		return
	}
	resource, _, err := h.group(ctx, role)
	if err != nil {
		scimFromErr(w, err)
		return
	}
	scimWrite(w, http.StatusOK, resource)
}

func (h *scimHandler) removeGroup(w http.ResponseWriter, r *http.Request) {
	ctx, ok := h.ctx(w, r)
	if !ok {
		return
	}
	role, err := h.role(ctx, r.PathValue("id"))
	if err != nil {
		scimFromErr(w, err)
		return
	}
	if _, err := h.roles.Delete(ctx, &roles.RoleNameRequest{Name: role.Name}); err != nil {
		scimFromErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
