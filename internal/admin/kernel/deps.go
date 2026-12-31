package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/metap-org/metap/internal/access"
	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/auth/identity"
	"github.com/metap-org/metap/pkg/auth/mail"
	"github.com/metap-org/metap/pkg/auth/sso"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/permission/rolestore"
	"github.com/metap-org/metap/pkg/tenancy"
)

// Audit entities: the names administrative changes are recorded under, so a trail reads the same
// whichever slice made the change.
const (
	AuditEntityUsers       = "meta_users"
	AuditEntityRoles       = "meta_roles"
	AuditEntityPolicies    = "meta_policies"
	AuditEntityOwner       = "metadata.tenant_owner"
	AuditEntitySSO         = "metadata.sso_config"
	AuditEntityCredentials = "meta_tenant_credentials"
	AuditEntityConfig      = "metadata.tenant_config"
)

// CredentialCapabilities is where this deployment can keep a credential's value.
type CredentialCapabilities struct {
	Database     bool
	External     bool
	ExternalKind string // "vault", "aws", "gcp"; "env" when none is configured
}

// CredentialManager is the store behind the Credentials tab (implemented over secrets.Manager).
// ref is always secrets.TenantCredentialRef, derived from the credential's own row, never supplied.
type CredentialManager interface {
	Capabilities() CredentialCapabilities
	Put(ctx context.Context, ref, source, value string) error
	Remove(ctx context.Context, ref string) error
	// Get reads a stored value for the service itself (changing a userpass's username keeps its
	// password); it is never sent to a client.
	Get(ctx context.Context, ref string) (string, error)
}

// Config is what the administrative services are built from.
type Config struct {
	Shared DBPool
	Router *tenancy.Router
	// Lifecycle is the tenancy service's side of the workspace (deletion, name); nil means none.
	Lifecycle tenancy.WorkspaceLifecycle
	// Audit records every administrative change; nil records nothing.
	Audit audit.Store
	// Sink, when set, makes an administrative change and its audit entry one transaction on the shared
	// database (Change); nil keeps "change, then record best-effort through Audit".
	Sink action.Sink
	// PublicURL is the origin people reach the service at; the SSO redirect URI is built from it.
	PublicURL string
	// Mailer sends invitation emails; nil sends none (the admin gets the link back instead).
	Mailer *mail.Mailer
	// PasswordPolicy is each tenant's minimum password length; nil means the platform minimum.
	PasswordPolicy identity.PasswordPolicy
	// APIKeyMaxDays is the tenant's cap on an API key's lifetime in days (auth.apiKeyMaxLifetimeDays);
	// nil or 0 means no tenant cap.
	APIKeyMaxDays func(ctx context.Context, tenant uuid.UUID) int
	// Credentials stores the tenant credentials the Credentials tab manages; nil serves none.
	Credentials CredentialManager
	// HTTPClient fetches a SAML provider's metadata from the URL an admin gives (nil: a plain client
	// with a timeout); a deployment can put its outbound-request guard here.
	HTTPClient *http.Client
	// TXTLookup resolves the DNS record that proves a domain is owned; nil uses the system resolver.
	TXTLookup sso.TXTLookup
	// ScopeParent is app.Options.ScopeParent; nil means no scope lies inside another.
	ScopeParent ScopeParentFunc
	// InviteLimits bind the admins of a scope, not those of the workspace.
	InviteLimits identity.InviteLimits
	// PeopleScopes is app.Options.PeopleScopes; nil means every member may be listed by any other.
	PeopleScopes PeopleScopesFunc
}

// PeopleScopesFunc is the scopes whose members a caller with no tenant-wide role may see listed.
type PeopleScopesFunc func(
	ctx context.Context,
	rc *permission.RequestContext,
) ([]permission.ScopeRef, error)

// ScopeParentFunc is the scope whose admins also administer scope, or the zero ScopeRef for none.
type ScopeParentFunc func(
	ctx context.Context,
	tenant uuid.UUID,
	scope permission.ScopeRef,
) (permission.ScopeRef, error)

// Gate is the caller checks of the deployment this Config describes.
func (c Config) Gate() Gate {
	return Gate{
		Shared:      c.Shared,
		ScopeParent: c.ScopeParent,
	}
}

// Databases is the databases this Config describes.
func (c Config) Databases() Databases {
	return Databases{
		Shared: c.Shared,
		Router: c.Router,
	}
}

// Journal is where this Config records administrative changes.
func (c Config) Journal() Journal {
	return Journal{
		Sink:  c.Sink,
		Audit: c.Audit,
	}
}

// Gate is who may call an administrative operation: the caller must hold the admin role (Admin), and an
// operation that creates lasting access also refuses a vendor's support session (AdminDurable). A slice
// that only needs the signed-in caller uses Authenticated or At directly.
type Gate struct {
	// Shared is the identity database, asked whether a member is a support session.
	Shared DBPool
	// IsSupport says whether a member is a vendor's support session; nil asks Shared. A unit test with
	// no database sets it.
	IsSupport SupportCheck
	// ScopeParent finds the scope another lies in; nil means none does.
	ScopeParent ScopeParentFunc
}

// Databases is what a slice's repository reads and writes: the shared identity database and, per
// tenant, that tenant's own (through the router).
type Databases struct {
	Shared DBPool
	Router *tenancy.Router
}

// Admin is the caller, who must hold the admin role (and the admin OAuth2 scope).
func (g Gate) Admin(ctx context.Context) (Caller, error) { return At(ctx, access.Admin) }

// AdminDurable is Admin for an action that creates access outliving the moment: a person, a service
// account, a key, a role, a password or MFA reset, a sign-in provider. A support session (vendor
// access, time-boxed by a grant) is refused, so revoking or lapsing the grant really ends it.
func (g Gate) AdminDurable(ctx context.Context) (Caller, error) {
	return Durable(ctx, g.supportCheck())
}

// ScopeAdmin is the caller, who must be a tenant admin or hold the admin role inside some scope. The
// operation still checks the scope it acts on (access.AdminOfScope).
func (g Gate) ScopeAdmin(ctx context.Context) (Caller, error) { return At(ctx, access.ScopeAdmin) }

// ScopeAdminDurable is ScopeAdmin for an action that creates lasting access: a support session is
// refused, as in AdminDurable.
func (g Gate) ScopeAdminDurable(ctx context.Context) (Caller, error) {
	return durableAt(ctx, access.ScopeAdmin, g.supportCheck())
}

// AdminOf refuses a caller who administers neither scope nor the scope it lies in. The answer is the
// same for a scope that does not exist.
func (g Gate) AdminOf(ctx context.Context, c Caller, scope permission.ScopeRef) error {
	if access.AdminOfScope(c.RC, scope.Type, scope.ID) {
		return nil
	}
	if g.ScopeParent != nil {
		parent, err := g.ScopeParent(ctx, c.Tenant, scope)
		if err != nil {
			return err
		}
		if access.AdminOfScope(c.RC, parent.Type, parent.ID) {
			return nil
		}
	}
	return Err(http.StatusForbidden, errcode.Forbidden, "You do not administer this scope.")
}

func (g Gate) supportCheck() SupportCheck {
	if g.IsSupport != nil {
		return g.IsSupport
	}
	return func(ctx context.Context, tenant, member uuid.UUID) (bool, error) {
		return identity.IsSupportSessionMember(ctx, g.Shared, tenant, member)
	}
}

// SupportSessionRefusal says why rc may not use an access.Durable operation because it is a
// vendor's support session ("" when it may). It needs the database, so it is not part of
// access.Refusal; the route gate and AdminDurable both ask it.
func SupportSessionRefusal(
	ctx context.Context,
	cfg Config,
	rc *permission.RequestContext,
) (string, error) {
	tenant, err := uuid.Parse(rc.TenantID)
	if err != nil {
		return "", nil
	}
	self, err := uuid.Parse(rc.UserID)
	if err != nil || self == uuid.Nil {
		return "", nil
	}
	support, err := identity.IsSupportSessionMember(ctx, cfg.Shared, tenant, self)
	if err != nil {
		return "", err
	}
	if support {
		return SupportRefusal, nil
	}
	return "", nil
}

// WithTenantTx runs fn in a transaction on tenant's own database (where user_roles live).
func (d Databases) WithTenantTx(
	ctx context.Context,
	tenant uuid.UUID,
	fn func(db rolestore.DBTX) error,
) error {
	tx, err := d.Router.Begin(ctx, tenant)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// KnownRoles is what a member may be given: the tenant's role catalog (roadmap 114), whose built-in
// rows are created on first use. A name outside it is a typo, not a role.
func (d Databases) KnownRoles(ctx context.Context, tenant uuid.UUID) ([]string, error) {
	var roles []string
	err := d.WithTenantTx(ctx, tenant, func(db rolestore.DBTX) error {
		if err := rolestore.EnsureBuiltinRoles(ctx, db, tenant); err != nil {
			return err
		}
		var err error
		roles, err = rolestore.RoleNames(ctx, db, tenant)
		return err
	})
	return roles, err
}

// CheckRoles is nil when every role is in the tenant's catalog, else the 400 that names the first
// that is not.
func (d Databases) CheckRoles(ctx context.Context, tenant uuid.UUID, roles []string) error {
	known, err := d.KnownRoles(ctx, tenant)
	if err != nil {
		return err
	}
	return UnknownRoles(known, roles)
}

// UnknownRoles is nil when every role is in known, else the 400 naming the first that is not. Pure.
func UnknownRoles(known, roles []string) error {
	for _, r := range roles {
		if !slices.Contains(known, r) {
			return &action.Error{
				Status:      http.StatusBadRequest,
				Code:        errcode.ValidationFailed,
				Message:     "Unknown role " + r + ".",
				FieldErrors: map[string][]string{"roles": {"unknown role " + r}},
			}
		}
	}
	return nil
}

// TenantErr maps the errors of the workspace lifecycle (and identity's) onto the platform envelope.
func TenantErr(err error) error {
	if errors.Is(err, tenancy.ErrNoLifecycle) {
		return Err(
			http.StatusNotImplemented,
			errcode.NotSupported,
			"This deployment does not manage workspaces.",
		)
	}
	return IdentityErr(err)
}

// DisplayNameOf is how the caller signs an invitation: their display name, else their email ("" for a
// subject that is not a person).
func (d Databases) DisplayNameOf(ctx context.Context, c Caller) string {
	if c.Self == uuid.Nil {
		return ""
	}
	m, err := identity.GetMember(ctx, d.Shared, c.Tenant, c.Self)
	if err != nil {
		return ""
	}
	if m.DisplayName != "" {
		return m.DisplayName
	}
	return m.Email
}

// DB is the shared identity database as the statements of pkg/auth/identity take it: each runs on the
// transaction of the unit of work in its context when there is one on the shared database, else on
// the pool, so it can sit inside a change without asking the pool for a second connection.
func (d Databases) DB() IdentityDB { return IdentityDB{Pool: d.Shared} }

// JSONOr is raw when it holds valid JSON, else fallback ("null", "{}").
func JSONOr(raw []byte, fallback string) json.RawMessage {
	if len(raw) == 0 || !json.Valid(raw) {
		return json.RawMessage(fallback)
	}
	return json.RawMessage(raw)
}
