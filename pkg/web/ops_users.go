// Admin operations: users, their credentials and service accounts.

package web

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/admin/apikeys"
	"github.com/metap-org/metap/internal/admin/credentials"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/internal/admin/users"
	"github.com/metap-org/metap/pkg/action"
)

func registerCredentialOperations(api huma.API, state *State, s *credentials.Service) {
	const tag = "Credentials"
	adminOp(
		api,
		state,
		opOf(
			"listCredentials",
			http.MethodGet,
			"/admin/credentials",
			"The tenant's credentials, where they are used, and where this deployment can store them",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*credentials.CredentialsView, error) {
			return s.List(ctx, &admin.Empty{})
		},
	)
	create := opOf(
		"createCredential",
		http.MethodPost,
		"/admin/credentials",
		"Add a credential (write-only value)",
		tag,
	)
	create.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		create,
		func(ctx context.Context, in *bodyIn[credentials.CreateCredentialRequest]) (*credentials.CredentialsView, error) {
			return s.Create(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"updateCredential",
			http.MethodPatch,
			"/admin/credentials/{id}",
			"Rename a credential, replace its value, or move it to the other store",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[credentials.UpdateCredentialRequest]) (*credentials.CredentialsView, error) {
			in.Body.Id = in.ID
			return s.Update(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"deleteCredential",
			http.MethodDelete,
			"/admin/credentials/{id}",
			"Remove a credential no job uses",
			tag,
		),
		func(ctx context.Context, in *idPath) (*credentials.CredentialsView, error) {
			return s.Delete(ctx, &credentials.CredentialIdRequest{Id: in.ID})
		},
	)
}

type listUsersIn struct {
	Search string `query:"search"`
	Status string `query:"status"`
	Role   string `query:"role"`
	Offset int32  `query:"offset"`
	Limit  int32  `query:"limit"`
}

type roleBody struct {
	Role      string `json:"role"`
	ScopeType string `json:"scopeType,omitempty"`
	ScopeID   string `json:"scopeId,omitempty"`
}

type revokeRoleIn struct {
	ID        string `path:"id"`
	Role      string `path:"role"`
	ScopeType string `            query:"scopeType"`
	ScopeID   string `            query:"scopeId"`
}

type userAuditIn struct {
	ID string `path:"id"`
	pageQuery
}

type scopeMembersIn struct {
	ScopeType string `query:"scopeType"`
	ScopeID   string `query:"scopeId"`
}

type removeScopeMemberIn struct {
	UserID    string `path:"userId"`
	Role      string `path:"role"`
	ScopeType string `              query:"scopeType"`
	ScopeID   string `              query:"scopeId"`
}

func registerUserOperations(api huma.API, state *State, s *users.Service) {
	registerMemberOperations(api, state, s)
	registerRoleAssignmentOperations(api, state, s)
	registerServiceAccountOperations(api, state, s)
}

const (
	usersTag = "Users"
	userPath = "/admin/users/{id}"
)

func userID(v string) *users.UserIdRequest { return &users.UserIdRequest{Id: v} }

func registerMemberOperations(api huma.API, state *State, s *users.Service) {
	const tag = usersTag

	adminOp(
		api,
		state,
		opOf("listUsers", http.MethodGet, "/admin/users", "Members of the caller's tenant", tag),
		func(ctx context.Context, in *listUsersIn) (*users.ListUsersResponse, error) {
			return s.List(ctx, &users.ListUsersRequest{
				Search: in.Search,
				Status: in.Status,
				Role:   in.Role,
				Offset: in.Offset,
				Limit:  in.Limit,
			})
		},
	)
	createUser := opOf(
		"createUser",
		http.MethodPost,
		"/admin/users",
		"Add a member with a password",
		tag,
	)
	createUser.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		createUser,
		func(ctx context.Context, in *bodyIn[users.CreateUserRequest]) (*users.CreateUserResponse, error) {
			return s.Create(ctx, &in.Body)
		},
	)
	invite := opOf(
		"inviteUser",
		http.MethodPost,
		"/admin/invitations",
		"Invite someone by email",
		tag,
	)
	invite.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		invite,
		func(ctx context.Context, in *bodyIn[users.InviteUserRequest]) (*users.InviteUserResponse, error) {
			return s.Invite(ctx, &in.Body)
		},
	)
	registerOneMemberOperations(api, state, s)
}

// registerOneMemberOperations serves what acts on a member that already exists.
func registerOneMemberOperations(api huma.API, state *State, s *users.Service) {
	const tag = usersTag
	id := userID

	adminOp(api, state, opOf("getUser", http.MethodGet, userPath, "One member", tag),
		func(ctx context.Context, in *idPath) (*users.User, error) { return s.Get(ctx, id(in.ID)) })
	adminOp(
		api,
		state,
		opOf(
			"updateUser",
			http.MethodPatch,
			userPath,
			"Change a member's display name",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[users.UpdateUserRequest]) (*users.User, error) {
			in.Body.Id = in.ID
			return s.Update(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"removeUser",
			http.MethodDelete,
			userPath,
			"Remove a member from the tenant",
			tag,
		),
		func(ctx context.Context, in *idPath) (*admin.Empty, error) { return s.Remove(ctx, id(in.ID)) },
	)
	adminOp(
		api,
		state,
		opOf("disableUser", http.MethodPost, "/admin/users/{id}/disable", "Disable a member", tag),
		func(ctx context.Context, in *idPath) (*users.User, error) { return s.Disable(ctx, id(in.ID)) },
	)
	adminOp(
		api,
		state,
		opOf(
			"enableUser",
			http.MethodPost,
			"/admin/users/{id}/enable",
			"Enable a member (also unlocks)",
			tag,
		),
		func(ctx context.Context, in *idPath) (*users.User, error) { return s.Enable(ctx, id(in.ID)) },
	)
	adminNoContent(
		api,
		state,
		opOf(
			"resetUserPassword",
			http.MethodPost,
			"/admin/users/{id}/password",
			"Set a member's password",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[users.ResetPasswordRequest]) (*admin.Empty, error) {
			in.Body.Id = in.ID
			return s.ResetPassword(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"resetUserMfa",
			http.MethodPost,
			"/admin/users/{id}/mfa/reset",
			"Turn off a member's two-step sign-in",
			tag,
		),
		func(ctx context.Context, in *idPath) (*admin.Empty, error) { return s.ResetMfa(ctx, id(in.ID)) },
	)
	adminOp(
		api,
		state,
		opOf(
			"resendInvitation",
			http.MethodPost,
			"/admin/users/{id}/invitation/resend",
			"Send an invited member a fresh link",
			tag,
		),
		func(ctx context.Context, in *idPath) (*users.InviteUserResponse, error) {
			return s.ResendInvitation(ctx, id(in.ID))
		},
	)
}

func registerRoleAssignmentOperations(api huma.API, state *State, s *users.Service) {
	const tag = usersTag

	adminOp(
		api,
		state,
		opOf(
			"assignRole",
			http.MethodPost,
			"/admin/users/{id}/roles",
			"Grant a role, tenant-wide or inside a scope",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[roleBody]) (*users.User, error) {
			return s.AssignRole(ctx, &users.RoleRequest{
				Id:        in.ID,
				Role:      in.Body.Role,
				ScopeType: in.Body.ScopeType,
				ScopeId:   in.Body.ScopeID,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"revokeRole",
			http.MethodDelete,
			"/admin/users/{id}/roles/{role}",
			"Take a role away",
			tag,
		),
		func(ctx context.Context, in *revokeRoleIn) (*users.User, error) {
			return s.RevokeRole(ctx, &users.RoleRequest{
				Id:        in.ID,
				Role:      in.Role,
				ScopeType: in.ScopeType,
				ScopeId:   in.ScopeID,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"listUserAudit",
			http.MethodGet,
			"/admin/users/{id}/audit",
			"Changes made to a member",
			tag,
		),
		func(ctx context.Context, in *userAuditIn) (*admin.ListUserAuditResponse, error) {
			return s.ListAudit(ctx, &users.ListUserAuditRequest{
				Id:     in.ID,
				Cursor: in.Cursor,
				Limit:  in.Limit,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"listScopeMembers",
			http.MethodGet,
			"/admin/scope-members",
			"Who holds a role inside one scope",
			tag,
		),
		func(ctx context.Context, in *scopeMembersIn) (*users.ListScopeMembersResponse, error) {
			return s.ListScopeMembers(ctx, &users.ScopeRequest{
				ScopeType: in.ScopeType,
				ScopeId:   in.ScopeID,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"addScopeMember",
			http.MethodPost,
			"/admin/scope-members",
			"Give a person a role inside one scope, inviting them if they are new",
			tag,
		),
		func(ctx context.Context, in *bodyIn[users.AddScopeMemberRequest]) (*users.AddScopeMemberResponse, error) {
			return s.AddScopeMember(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"removeScopeMember",
			http.MethodDelete,
			"/admin/scope-members/{userId}/{role}",
			"Take a role inside one scope away",
			tag,
		),
		func(ctx context.Context, in *removeScopeMemberIn) (*admin.Empty, error) {
			return s.RemoveScopeMember(ctx, &users.RemoveScopeMemberRequest{
				UserId:    in.UserID,
				Role:      in.Role,
				ScopeType: in.ScopeType,
				ScopeId:   in.ScopeID,
			})
		},
	)
}

func registerServiceAccountOperations(api huma.API, state *State, s *users.Service) {
	const tag = usersTag

	// Service accounts and API keys (roadmap 115 M5).
	adminOp(
		api,
		state,
		opOf(
			"listServiceAccounts",
			http.MethodGet,
			"/admin/service-accounts",
			"The tenant's service accounts",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*users.ListUsersResponse, error) {
			return s.ListServiceAccounts(ctx, &admin.Empty{})
		},
	)
	createSA := opOf(
		"createServiceAccount",
		http.MethodPost,
		"/admin/service-accounts",
		"Add a service account",
		tag,
	)
	createSA.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		createSA,
		func(ctx context.Context, in *bodyIn[users.CreateServiceAccountRequest]) (*users.User, error) {
			return s.CreateServiceAccount(ctx, &in.Body)
		},
	)
	cfg := state.Identity
	keys := apikeys.New(apikeys.NewPgAPIKeyRepository(kernel.IdentityDB{Pool: cfg.Shared}), kernel.StoreAuditor{Store: cfg.Audit}, cfg.APIKeyMaxDays, nil).
		WithSink(action.NewSink(state.Router))
	adminOp(
		api,
		state,
		opOf(
			"listApiKeys",
			http.MethodGet,
			"/admin/users/{id}/api-keys",
			"A member's API keys",
			tag,
		),
		func(ctx context.Context, in *idPath) (*apikeys.ListApiKeysResponse, error) {
			return keys.List(ctx, in.ID)
		},
	)
	createKey := opOf(
		"createApiKey",
		http.MethodPost,
		"/admin/users/{id}/api-keys",
		"Issue an API key (the secret is shown once)",
		tag,
	)
	createKey.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		createKey,
		func(ctx context.Context, in *idBodyIn[apikeys.CreateApiKeyRequest]) (*apikeys.CreateApiKeyResponse, error) {
			in.Body.UserId = in.ID
			return keys.Create(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf("revokeApiKey", http.MethodDelete, "/admin/api-keys/{id}", "Revoke an API key", tag),
		func(ctx context.Context, in *idPath) (*admin.Empty, error) {
			return &admin.Empty{}, keys.Revoke(ctx, in.ID)
		},
	)
}
