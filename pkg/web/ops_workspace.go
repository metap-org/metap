// Admin operations: the workspace (audit, sign-in, ownership, support access) and SCIM's caller.

package web

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/metap-org/metap/internal/admin"
	adminowner "github.com/metap-org/metap/internal/admin/owner"
	"github.com/metap-org/metap/internal/admin/ssoconfig"
	"github.com/metap-org/metap/internal/admin/support"
	"github.com/metap-org/metap/internal/admin/trail"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
)

type searchAuditIn struct {
	Actor   string   `query:"actor"`
	Entity  string   `query:"entity"`
	Record  string   `query:"record"`
	Actions []string `query:"actions"`
	From    string   `query:"from"`
	To      string   `query:"to"`
	pageQuery
}

// registerWorkspaceOperations: the tenant's own security surface (audit search, support access,
// ownership, SSO) — roadmap 115 M8-M11.
func registerWorkspaceOperations(api huma.API, state *State, cfg admin.IdentityConfig) {
	registerAuditTrailOperations(api, state, trail.New(cfg.Audit))
	registerSupportAccessOperations(
		api,
		state,
		support.New(
			support.NewPgSupportRepository(cfg.Databases()),
			cfg.Gate(),
			cfg.Journal(),
		),
	)
	registerOwnerOperations(api, state, admin.NewOwnerService(cfg))
	ssoService := admin.NewSsoService(cfg)
	registerSsoOperations(api, state, ssoService)
	registerSsoConnectionOperations(api, state, ssoService)
}

const (
	ssoPath  = "/admin/sso"
	samlPath = "/admin/sso/saml"
)

func registerAuditTrailOperations(api huma.API, state *State, trailSvc *trail.Service) {
	adminOp(
		api,
		state,
		opOf(
			"searchAudit",
			http.MethodGet,
			"/admin/audit",
			"Search the tenant's audit trail",
			"Audit",
		),
		func(ctx context.Context, in *searchAuditIn) (*trail.SearchAuditResponse, error) {
			return trailSvc.Search(ctx, &trail.SearchAuditRequest{
				ActorUserId: in.Actor,
				Entity:      in.Entity,
				RecordId:    in.Record,
				Actions:     in.Actions,
				From:        in.From,
				To:          in.To,
				Cursor:      in.Cursor,
				Limit:       in.Limit,
			})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"verifyAuditChain",
			http.MethodPost,
			"/admin/audit/verify",
			"Check the audit trail's hash chain",
			"Audit",
		),
		func(ctx context.Context, _ *struct{}) (*trail.AuditChainReport, error) {
			return trailSvc.Verify(ctx)
		},
	)
}

func registerSupportAccessOperations(api huma.API, state *State, supportSvc *support.Service) {
	adminOp(
		api,
		state,
		opOf(
			"listSupportGrants",
			http.MethodGet,
			"/admin/support-grants",
			"Support access the tenant granted",
			"Support",
		),
		func(ctx context.Context, _ *struct{}) (*support.ListSupportGrantsResponse, error) {
			return supportSvc.List(ctx)
		},
	)
	grant := opOf(
		"grantSupportAccess",
		http.MethodPost,
		"/admin/support-grants",
		"Let platform support in, for a while",
		"Support",
	)
	grant.DefaultStatus = http.StatusCreated
	adminOp(
		api,
		state,
		grant,
		func(ctx context.Context, in *bodyIn[support.GrantSupportAccessRequest]) (*support.SupportGrant, error) {
			return supportSvc.Grant(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"revokeSupportGrant",
			http.MethodPost,
			"/admin/support-grants/{id}/revoke",
			"End a support grant early",
			"Support",
		),
		func(ctx context.Context, in *idPath) (*support.SupportGrant, error) {
			return supportSvc.Revoke(ctx, &support.SupportGrantIdRequest{Id: in.ID})
		},
	)
}

func registerOwnerOperations(api huma.API, state *State, owner *adminowner.Service) {
	empty := &admin.Empty{}

	adminOp(
		api,
		state,
		opOf(
			"getOwnerStatus",
			http.MethodGet,
			"/admin/owner",
			"Who owns the tenant, and any open recovery",
			"Owner",
		),
		func(ctx context.Context, _ *struct{}) (*adminowner.OwnerStatus, error) {
			return owner.GetStatus(ctx, empty)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"transferOwnership",
			http.MethodPost,
			"/admin/owner/transfer",
			"Hand ownership to another member",
			"Owner",
		),
		func(ctx context.Context, in *bodyIn[adminowner.TransferOwnershipRequest]) (*adminowner.OwnerStatus, error) {
			return owner.Transfer(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"requestWorkspaceDeletion",
			http.MethodPost,
			"/admin/workspace/deletion",
			"Delete the workspace after the retention period (the owner)",
			"Owner",
		),
		func(ctx context.Context, in *bodyIn[adminowner.RequestWorkspaceDeletionRequest]) (*adminowner.WorkspaceDeletion, error) {
			return owner.RequestWorkspaceDeletion(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"cancelOwnerRecovery",
			http.MethodPost,
			"/admin/owner/recovery/cancel",
			"Stop an owner recovery (the owner)",
			"Owner",
		),
		func(ctx context.Context, _ *struct{}) (*adminowner.OwnerStatus, error) {
			return owner.CancelRecovery(ctx, empty)
		},
	)
}

func registerSsoOperations(api huma.API, state *State, sso *ssoconfig.Service) {
	empty := &admin.Empty{}

	adminOp(
		api,
		state,
		opOf(
			"getSsoConfig",
			http.MethodGet,
			ssoPath,
			"The tenant's single sign-on setup",
			"SSO",
		),
		func(ctx context.Context, _ *struct{}) (*ssoconfig.SsoConfig, error) {
			return sso.GetOidc(ctx, empty)
		},
	)
	adminOp(
		api,
		state,
		opOf("setSsoConfig", http.MethodPut, ssoPath, "Set up single sign-on", "SSO"),
		func(ctx context.Context, in *bodyIn[ssoconfig.SetSsoConfigRequest]) (*ssoconfig.SsoConfig, error) {
			return sso.SetOidc(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"getSamlConfig",
			http.MethodGet,
			samlPath,
			"The tenant's SAML single sign-on setup",
			"SSO",
		),
		func(ctx context.Context, _ *struct{}) (*ssoconfig.SamlConfig, error) {
			return sso.GetSaml(ctx, empty)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"setSamlConfig",
			http.MethodPut,
			samlPath,
			"Set up SAML single sign-on",
			"SSO",
		),
		func(ctx context.Context, in *bodyIn[ssoconfig.SetSamlConfigRequest]) (*ssoconfig.SamlConfig, error) {
			return sso.SetSaml(ctx, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"deleteSamlConfig",
			http.MethodDelete,
			samlPath,
			"Remove SAML single sign-on",
			"SSO",
		),
		func(ctx context.Context, _ *struct{}) (*admin.Empty, error) {
			return sso.DeleteSaml(ctx, empty)
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"verifySsoDomain",
			http.MethodPost,
			"/admin/sso/domains/{domain}/verify",
			"Check the DNS record that proves a domain is owned",
			"SSO",
		),
		func(ctx context.Context, in *struct {
			Domain string `path:"domain"`
		}) (*ssoconfig.SsoConfig, error) {
			return sso.VerifyDomain(ctx, &ssoconfig.VerifySsoDomainRequest{Domain: in.Domain})
		},
	)
	adminNoContent(
		api,
		state,
		opOf("deleteSsoConfig", http.MethodDelete, ssoPath, "Remove single sign-on", "SSO"),
		func(ctx context.Context, _ *struct{}) (*admin.Empty, error) {
			return sso.DeleteOidc(ctx, empty)
		},
	)
}

// registerSsoConnectionOperations is the connections API (roadmap 133): one connection per identity
// provider, each with its own domains.
func registerSsoConnectionOperations(api huma.API, state *State, sso *ssoconfig.Service) {
	const (
		tag        = "SSO"
		connPath   = "/admin/sso/connections"
		onePath    = connPath + "/{id}"
		domainPath = onePath + "/domains/{domain}"
	)
	type domainIn struct {
		ID     string `path:"id"`
		Domain string `path:"domain"`
	}
	one := func(in *idPath) *ssoconfig.ConnectionIDRequest {
		return &ssoconfig.ConnectionIDRequest{Id: in.ID}
	}
	domain := func(in *domainIn) *ssoconfig.ConnectionDomainRequest {
		return &ssoconfig.ConnectionDomainRequest{
			Id:     in.ID,
			Domain: in.Domain,
		}
	}

	adminOp(
		api,
		state,
		opOf("listSsoConnections", http.MethodGet, connPath, "The single sign-on connections", tag),
		func(ctx context.Context, _ *struct{}) (*ssoconfig.ListSsoConnectionsResponse, error) {
			return sso.ListConnections(ctx, &admin.Empty{})
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"createSsoConnection",
			http.MethodPost,
			connPath,
			"Connect an identity provider",
			tag,
		),
		func(
			ctx context.Context,
			in *bodyIn[ssoconfig.SaveSsoConnectionRequest],
		) (*ssoconfig.SsoConnection, error) {
			return sso.CreateConnection(ctx, &in.Body)
		},
	)
	adminOp(
		api,
		state,
		opOf("getSsoConnection", http.MethodGet, onePath, "One single sign-on connection", tag),
		func(ctx context.Context, in *idPath) (*ssoconfig.SsoConnection, error) {
			return sso.GetConnection(ctx, one(in))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"updateSsoConnection",
			http.MethodPut,
			onePath,
			"Replace a connection's settings",
			tag,
		),
		func(
			ctx context.Context,
			in *idBodyIn[ssoconfig.SaveSsoConnectionRequest],
		) (*ssoconfig.SsoConnection, error) {
			return sso.UpdateConnection(ctx, in.ID, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"deleteSsoConnection",
			http.MethodDelete,
			onePath,
			"Remove a single sign-on connection",
			tag,
		),
		func(ctx context.Context, in *idPath) (*admin.Empty, error) {
			return sso.DeleteConnection(ctx, one(in))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"addSsoConnectionDomain",
			http.MethodPost,
			onePath+"/domains",
			"Give a domain to a connection",
			tag,
		),
		func(
			ctx context.Context,
			in *idBodyIn[ssoconfig.AddSsoDomainRequest],
		) (*ssoconfig.SsoConnection, error) {
			return sso.AddConnectionDomain(ctx, in.ID, &in.Body)
		},
	)
	adminNoContent(
		api,
		state,
		opOf(
			"removeSsoConnectionDomain",
			http.MethodDelete,
			domainPath,
			"Take a domain from a connection",
			tag,
		),
		func(ctx context.Context, in *domainIn) (*admin.Empty, error) {
			return sso.RemoveConnectionDomain(ctx, domain(in))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"verifySsoConnectionDomain",
			http.MethodPost,
			domainPath+"/verify",
			"Check the DNS record that proves a connection's domain is owned",
			tag,
		),
		func(ctx context.Context, in *domainIn) (*ssoconfig.SsoConnection, error) {
			return sso.VerifyConnectionDomain(ctx, domain(in))
		},
	)
	adminOp(
		api,
		state,
		opOf(
			"testSsoConnection",
			http.MethodPost,
			onePath+"/test",
			"Ask the identity provider whether the connection's settings work",
			tag,
		),
		func(ctx context.Context, in *idPath) (*ssoconfig.SsoConnectionTest, error) {
			return sso.TestConnection(ctx, one(in))
		},
	)
}

// scimAuthenticate is SCIM's bearer-token check: the same authentication every route uses.
func scimAuthenticate(state *State) SCIMAuthenticator {
	return func(r *http.Request) (*permission.RequestContext, error) {
		rc, authErr := authenticate(r.Context(), state, r)
		if authErr != nil {
			code := authErr.code
			if code == "" {
				code = errcode.Unauthorized
				if authErr.status == http.StatusForbidden {
					code = errcode.Forbidden
				}
			}
			return nil, action.NewError(uint16(authErr.status), code, authErr.message)
		}
		return rc, nil
	}
}
