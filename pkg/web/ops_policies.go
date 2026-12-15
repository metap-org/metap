// Admin operations: permission policies and settings.

package web

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/internal/admin/policies"
	"github.com/metap-org/metap/internal/admin/preferences"
	"github.com/metap-org/metap/internal/admin/settings"
	"github.com/metap-org/metap/pkg/action"
)

// registerCredentialOperations: the Credentials tab (named tenant credentials, stored encrypted in
// the database or in the deployment's secret manager). Values are write-only.
type policiesIn struct {
	Entity string `query:"entity"`
}

type userIDPath struct {
	UserID string `path:"userId"`
}

// registerPolicyOperations: the permission matrix and the advanced policy editor. They need no
// identity database (PermissionService only), so a verify-only service serves them too.
func registerPolicyOperations(api huma.API, state *State) {
	const tag = "Policies"
	deps := kernel.Deps{Config: kernel.Config{
		Audit: state.Audit,
		Sink:  action.NewSink(state.Router),
	}}
	s := policies.New(
		policies.NewPgPolicyRepository(state.Permissions),
		state.ContextAttributesCache,
		deps,
	)

	adminOp(
		api,
		state,
		opOf("listPolicies", http.MethodGet, "/admin/policies", "The tenant's policies", tag),
		func(ctx context.Context, in *policiesIn) (*policies.PolicyList, error) {
			return s.List(ctx, &policies.ListPoliciesRequest{Entity: in.Entity})
		},
	)
	create := opOf("createPolicy", http.MethodPost, "/admin/policies", "Add a policy", tag)
	create.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		create,
		func(ctx context.Context, in *bodyIn[policies.CreatePolicyRequest]) (*policies.PolicyOne, error) {
			return s.Create(ctx, &in.Body)
		},
	)
	seed := opOf(
		"seedDefaultPolicies",
		http.MethodPost,
		"/admin/policies/seed-defaults",
		"Grant roles every action on an entity",
		tag,
	)
	seed.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		seed,
		func(ctx context.Context, in *bodyIn[policies.SeedDefaultPoliciesRequest]) (*policies.PolicyList, error) {
			return s.Seed(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"syncMatrixPolicies",
			http.MethodPut,
			"/admin/policies/matrix",
			"Replace an entity's basic policies with the matrix",
			tag,
		),
		func(ctx context.Context, in *bodyIn[policies.SyncMatrixRequest]) (*policies.PolicyList, error) {
			return s.SyncMatrix(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"explainPolicy",
			http.MethodPost,
			"/admin/policies/explain",
			"Which policies decide an action for the caller",
			tag,
		),
		func(ctx context.Context, in *bodyIn[policies.ExplainPolicyRequest]) (*policies.ExplainResponse, error) {
			return s.Explain(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf("deletePolicy", http.MethodDelete, "/admin/policies/{id}", "Delete a policy", tag),
		func(ctx context.Context, in *idPath) (*admin.Empty, error) {
			return s.Delete(ctx, &policies.PolicyIDRequest{ID: in.ID})
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"invalidateUserContext",
			http.MethodPost,
			"/admin/users/{userId}/context/invalidate",
			"Drop a member's cached context attributes",
			tag,
		),
		func(ctx context.Context, in *userIDPath) (*admin.Empty, error) {
			return s.InvalidateContext(ctx, &policies.UserIDRequest{UserID: in.UserID})
		},
	)
}

type configKeyPath struct {
	Key string `path:"key"`
}

type configKeyBodyIn struct {
	Key  string `path:"key"`
	Body struct {
		Value json.RawMessage `json:"value" required:"false"`
	}
}

// registerConfigOperations: the tenant's configuration (tenant admin) and the
// caller's own preferences. None needs the identity database.
func registerConfigOperations(api huma.API, state *State) {
	const tag = "Configuration"
	cfgDeps := kernel.Deps{Config: kernel.Config{
		Audit: state.Audit,
		Sink:  action.NewSink(state.Router),
	}}
	s := settings.New(
		settings.NewPgSettingRepository(
			state.Config,
			state.Router,
			settings.EffectiveConfigFunc(state.EffectiveConfig),
		),
		state.Permissions,
		cfgDeps,
	)

	adminOp(
		api,
		state,
		opOf(
			"listTenantConfig",
			http.MethodGet,
			"/admin/config",
			"The tenant's effective configuration",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*settings.TenantConfigList, error) {
			return s.ListTenant(ctx)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"setTenantConfig",
			http.MethodPut,
			"/admin/config/{key}",
			"Set the tenant's own value",
			tag,
		),
		func(ctx context.Context, in *configKeyBodyIn) (*settings.TenantConfigResult, error) {
			return s.SetTenant(ctx, &settings.SetConfigRequest{
				Key:   in.Key,
				Value: in.Body.Value,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"resetTenantConfig",
			http.MethodDelete,
			"/admin/config/{key}",
			"Clear the tenant's own value",
			tag,
		),
		func(ctx context.Context, in *configKeyPath) (*settings.TenantConfigResult, error) {
			return s.ResetTenant(ctx, &settings.ConfigKeyRequest{Key: in.Key})
		},
	)

	prefs := preferences.New(
		preferences.NewPgPreferenceRepository(kernel.IdentityDB{Pool: state.Pool}),
		state.Permissions,
	)
	adminOp(
		api,
		state,
		opOf(
			"getPreferences",
			http.MethodGet,
			"/preferences",
			"The caller's preferences",
			"Preferences",
		),
		func(ctx context.Context, _ *struct{}) (*preferences.PreferencesResult, error) {
			return prefs.Get(ctx)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"updatePreferences",
			http.MethodPut,
			"/preferences",
			"Change the caller's preferences",
			"Preferences",
		),
		func(ctx context.Context, in *bodyIn[preferences.Preferences]) (*preferences.PreferencesResult, error) {
			return prefs.Update(ctx, &in.Body)
		},
	)
}
