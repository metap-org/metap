// Operations on the caller's own account.

package web

import (
	"context"
	"github.com/google/uuid"
	"github.com/metap-org/metap/pkg/config"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/metap-org/metap/internal/admin"
	"github.com/metap-org/metap/internal/admin/account"
	"github.com/metap-org/metap/internal/admin/kernel"
	"github.com/metap-org/metap/internal/admin/mfa"
	"github.com/metap-org/metap/pkg/action"
)

type tenantUsersIn struct {
	Search string `query:"search"`
	Limit  int32  `query:"limit"`
}

func registerAccountOperations(api huma.API, state *State, s *account.Service) {
	const tag = "Account"
	empty := &admin.Empty{}

	adminOp(api, state, opOf("getMe", http.MethodGet, "/me", "The caller", tag),
		func(ctx context.Context, _ *struct{}) (*account.Me, error) { return s.Get(ctx, empty) })
	adminOp(
		api,
		state,
		opOf("updateMyProfile", http.MethodPatch, "/me", "Change the caller's display name", tag),
		func(ctx context.Context, in *bodyIn[account.UpdateProfileRequest]) (*account.Me, error) {
			return s.UpdateProfile(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"listTenantUsers",
			http.MethodGet,
			"/tenant-users",
			"Active members of the caller's tenant (for pickers)",
			tag,
		),
		func(ctx context.Context, in *tenantUsersIn) (*account.ListTenantUsersResponse, error) {
			return s.ListTenantUsers(ctx, &account.ListTenantUsersRequest{
				Search: in.Search,
				Limit:  in.Limit,
			})
		},
	)
	mfaSvc := mfa.New(mfa.NewPgMFARepository(kernel.IdentityDB{Pool: state.Identity.Shared}), kernel.StoreAuditor{Store: state.Identity.Audit}, nil).
		WithSink(action.NewSink(state.Router)).
		WithWebAuthn(state.WebAuthn).
		WithEnabled(func(ctx context.Context, tenant uuid.UUID) bool {
			return state.EffectiveConfig(ctx, tenant).GetBool(config.AuthWebAuthnEnabled)
		}).
		WithKeyPolicy(func(ctx context.Context, tenant uuid.UUID) mfa.KeyPolicy {
			cfg := state.EffectiveConfig(ctx, tenant)
			return mfa.KeyPolicy{
				AllowSynced: cfg.GetBool(config.AuthWebAuthnAllowSyncedKeys),
				AAGUIDs:     cfg.GetStrings(config.AuthWebAuthnAllowedAAGUIDs),
			}
		})
	adminOp(
		api,
		state,
		opOf("getMyMfa", http.MethodGet, "/me/mfa", "The caller's two-step sign-in status", tag),
		func(ctx context.Context, _ *struct{}) (*mfa.MfaStatus, error) { return mfaSvc.Status(ctx) },
	)
	adminOp(
		api,
		state,
		opOf(
			"beginMfaEnrollment",
			http.MethodPost,
			"/me/mfa/enrollment",
			"Start turning on two-step sign-in",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*mfa.MfaEnrollment, error) { return mfaSvc.Begin(ctx) },
	)
	adminOp(
		api,
		state,
		opOf(
			"confirmMfaEnrollment",
			http.MethodPost,
			"/me/mfa/enrollment/confirm",
			"Finish turning on two-step sign-in",
			tag,
		),
		func(ctx context.Context, in *bodyIn[mfa.MfaCodeRequest]) (*mfa.MfaRecoveryCodes, error) {
			return mfaSvc.Confirm(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf("disableMyMfa", http.MethodPost, "/me/mfa/disable", "Turn off two-step sign-in", tag),
		func(ctx context.Context, in *bodyIn[mfa.MfaCodeRequest]) (*admin.Empty, error) {
			return &admin.Empty{}, mfaSvc.Disable(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"regenerateRecoveryCodes",
			http.MethodPost,
			"/me/mfa/recovery-codes",
			"Replace the caller's recovery codes",
			tag,
		),
		func(ctx context.Context, in *bodyIn[mfa.MfaCodeRequest]) (*mfa.MfaRecoveryCodes, error) {
			return mfaSvc.RegenerateRecoveryCodes(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"beginWebauthnRegistration",
			http.MethodPost,
			"/me/mfa/webauthn/registration",
			"Start registering a security key or passkey",
			tag,
		),
		func(ctx context.Context, in *optionalBodyIn[mfa.WebauthnRegistrationBegin]) (*mfa.WebauthnRegistrationOptions, error) {
			return mfaSvc.BeginWebauthn(ctx, in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"confirmWebauthnRegistration",
			http.MethodPost,
			"/me/mfa/webauthn/registration/confirm",
			"Finish registering a security key or passkey",
			tag,
		),
		func(
			ctx context.Context,
			in *bodyIn[mfa.WebauthnRegistrationRequest],
		) (*mfa.WebauthnRegistered, error) {
			return mfaSvc.ConfirmWebauthn(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"renameWebauthnKey",
			http.MethodPatch,
			"/me/mfa/webauthn/{id}",
			"Rename a security key or passkey",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[mfa.WebauthnRename]) (*admin.Empty, error) {
			return &admin.Empty{}, mfaSvc.RenameWebauthn(ctx, in.ID, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"deleteWebauthnKey",
			http.MethodDelete,
			"/me/mfa/webauthn/{id}",
			"Remove a security key or passkey",
			tag,
		),
		func(ctx context.Context, in *idBodyIn[mfa.WebauthnProof]) (*admin.Empty, error) {
			return &admin.Empty{}, mfaSvc.RemoveWebauthn(ctx, in.ID, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"beginWebauthnStepUp",
			http.MethodPost,
			"/me/mfa/webauthn/assertion/options",
			"Start confirming a sensitive action with a security key",
			tag,
		),
		func(ctx context.Context, _ *struct{}) (*mfa.WebauthnRegistrationOptions, error) {
			return mfaSvc.StepUpOptions(ctx)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"finishWebauthnStepUp",
			http.MethodPost,
			"/me/mfa/webauthn/assertion",
			"Finish confirming with a security key: a one-use token for the next sensitive request",
			tag,
		),
		func(ctx context.Context, in *bodyIn[mfa.WebauthnAssertion]) (*mfa.WebauthnStepUp, error) {
			return mfaSvc.StepUp(ctx, &in.Body)
		},
	)
}
